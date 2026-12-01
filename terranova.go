// Package terranova runs Terraform projects from Git checkouts.
package terranova

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/hashicorp/go-version"
	"github.com/hashicorp/terraform-exec/tfexec"
	tfjson "github.com/hashicorp/terraform-json"
)

// Config describes a checkout and the Terraform process used to operate on it.
type Config struct {
	// WorkingDir uses an existing directory. If empty or nonexistent, a new
	// workspace/<uuid> directory relative to the process working directory is
	// used instead. It holds the cloned RepoURL, or is created empty without one.
	// The directory and any local state are retained after Close.
	WorkingDir string
	// RepoURL optionally clones a repository into the generated directory.
	// Cloning into an existing WorkingDir is rejected to protect its contents.
	RepoURL string
	// RepoAuth optionally supplies go-git authentication for a private repository.
	RepoAuth transport.AuthMethod
	// RepoRef is an optional branch, tag, or commit to check out after cloning.
	RepoRef string
	// SubDir optionally selects a Terraform root module inside the checkout.
	SubDir string
	// TerraformVersion is an exact release to install unless TerraformPath is set.
	// If empty, the latest stable release is resolved from HashiCorp's releases.
	TerraformVersion string
	// TerraformPath optionally uses an existing executable instead of downloading.
	TerraformPath string
	// CacheDir retains Terraform executables and providers (in providers/).
	// The default is os.UserCacheDir()/terranova/terraform. Provider caching
	// also applies with TerraformPath. Env["TF_PLUGIN_CACHE_DIR"] can override
	// the provider cache directory.
	CacheDir string
	// VarsFile is optional; relative paths are resolved from the root module.
	VarsFile string
	// Workspace is selected after Init. Empty preserves the current workspace.
	Workspace string
	// CreateWorkspace creates Workspace during Init if it does not exist.
	CreateWorkspace bool
	// Env overrides inherited environment variables for Terraform only.
	// Variables reserved by tfexec are rejected; use tfexec options for those.
	Env map[string]string
	// Stdout and Stderr optionally receive Terraform output.
	Stdout io.Writer
	Stderr io.Writer
}

// Project serializes operations on a Terraform working directory. Different
// Project instances must not operate on the same working directory concurrently.
type Project struct {
	mu              sync.Mutex
	tf              *tfexec.Terraform
	workDir         string
	varsFile        string
	closed          bool
	workspace       string
	createWorkspace bool
}

// New optionally clones a repository, then prepares Terraform. It does not run
// init or change infrastructure. A checkout is retained even if setup fails.
func New(ctx context.Context, cfg Config) (*Project, error) {
	if cfg.Workspace != "" {
		if err := validateWorkspaceName(cfg.Workspace); err != nil {
			return nil, err
		}
	} else if cfg.CreateWorkspace {
		return nil, errors.New("CreateWorkspace requires Workspace")
	}
	if cfg.RepoURL == "" && cfg.RepoRef != "" {
		return nil, errors.New("repository ref requires a repository URL")
	}
	if strings.HasPrefix(cfg.RepoRef, "-") {
		return nil, errors.New("repository ref must not begin with a dash")
	}
	var terraformVersion *version.Version
	if cfg.TerraformPath == "" && cfg.TerraformVersion != "" {
		v, parseErr := version.NewVersion(cfg.TerraformVersion)
		if parseErr != nil {
			return nil, fmt.Errorf("parse Terraform version: %w", parseErr)
		}
		terraformVersion = v
	}
	root, generated, err := resolveWorkingDir(cfg.WorkingDir)
	if err != nil {
		return nil, err
	}
	if cfg.RepoURL != "" {
		if err := clone(ctx, cfg.RepoURL, cfg.RepoRef, root, cfg.RepoAuth); err != nil {
			return nil, err
		}
	} else if generated {
		if err := os.Mkdir(root, 0700); err != nil {
			return nil, fmt.Errorf("create working directory: %w", err)
		}
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, fmt.Errorf("resolve checkout: %w", err)
	}
	if filepath.IsAbs(cfg.SubDir) {
		return nil, errors.New("SubDir must be relative to the checkout")
	}
	workDir, err := filepath.EvalSymlinks(filepath.Join(root, cfg.SubDir))
	if err != nil {
		return nil, fmt.Errorf("resolve root module: %w", err)
	}
	rel, err := filepath.Rel(root, workDir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, errors.New("SubDir must stay inside the checkout")
	}
	info, err := os.Stat(workDir)
	if err != nil {
		return nil, fmt.Errorf("stat root module: %w", err)
	}
	if !info.IsDir() {
		return nil, errors.New("root module must be a directory")
	}
	varsFile := cfg.VarsFile
	if varsFile != "" {
		if !filepath.IsAbs(varsFile) {
			varsFile = filepath.Join(workDir, varsFile)
		}
		info, err := os.Stat(varsFile)
		if err != nil {
			return nil, fmt.Errorf("stat vars file: %w", err)
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("vars file must be a regular file")
		}
	}
	env := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := strings.Cut(entry, "=")
		if ok {
			env[key] = value
		}
	}
	// tfexec manages its reserved variables itself. Reject explicit overrides,
	// while removing inherited reserved values before supplying the merged map.
	tfexec.CleanEnv(env)
	for key, value := range cfg.Env {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid environment variable name or value for %q", key)
		}
		env[key] = value
	}
	if prohibited := tfexec.ProhibitedEnv(env); len(prohibited) != 0 {
		return nil, fmt.Errorf("environment variables reserved by tfexec: %s", strings.Join(prohibited, ", "))
	}
	cacheDir, err := resolveCacheDir(cfg.CacheDir)
	if err != nil {
		return nil, err
	}
	if err := configureProviderCache(cacheDir, env); err != nil {
		return nil, err
	}
	execPath := cfg.TerraformPath
	if cfg.TerraformPath == "" {
		execPath, err = cachedTerraform(ctx, cacheDir, terraformVersion)
		if err != nil {
			return nil, fmt.Errorf("install Terraform: %w", err)
		}
	} else {
		execPath, err = exec.LookPath(execPath)
		if err != nil {
			return nil, fmt.Errorf("find Terraform executable: %w", err)
		}
		execPath, err = filepath.Abs(execPath)
		if err != nil {
			return nil, fmt.Errorf("resolve Terraform executable: %w", err)
		}
	}
	tf, err := tfexec.NewTerraform(workDir, execPath)
	if err != nil {
		return nil, fmt.Errorf("configure Terraform: %w", err)
	}
	if err := tf.SetEnv(env); err != nil {
		return nil, fmt.Errorf("configure Terraform environment: %w", err)
	}
	tf.SetStdout(cfg.Stdout)
	tf.SetStderr(cfg.Stderr)
	return &Project{tf: tf, workDir: workDir, varsFile: varsFile, workspace: cfg.Workspace, createWorkspace: cfg.CreateWorkspace}, nil
}

func resolveWorkingDir(requested string) (path string, generated bool, err error) {
	if requested != "" {
		if _, err := os.Stat(requested); err == nil {
			path, err := filepath.Abs(requested)
			return path, false, err
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", false, fmt.Errorf("inspect working directory: %w", err)
		}
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", false, fmt.Errorf("generate working directory UUID: %w", err)
	}
	id[6] = id[6]&0x0f | 0x40 // UUID version 4.
	id[8] = id[8]&0x3f | 0x80 // RFC 4122 variant.
	name := fmt.Sprintf("%x-%x-%x-%x-%x", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	parent, err := filepath.Abs("workspace")
	if err != nil {
		return "", false, fmt.Errorf("resolve workspace directory: %w", err)
	}
	if err := os.MkdirAll(parent, 0700); err != nil {
		return "", false, fmt.Errorf("create workspace directory: %w", err)
	}
	return filepath.Join(parent, name), true, nil
}

func clone(ctx context.Context, repository, ref, destination string, auth transport.AuthMethod) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("git clone: %w", err)
	}
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		if err != nil {
			return fmt.Errorf("check clone destination: %w", err)
		}
		return errors.New("clone destination already exists")
	}
	repo, err := git.PlainCloneContext(ctx, destination, false, &git.CloneOptions{
		URL:  repository,
		Auth: auth,
	})
	if err != nil {
		return fmt.Errorf("git clone: %w", err)
	}
	if ref != "" {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("git checkout: %w", err)
		}
		hash, err := repo.ResolveRevision(plumbing.Revision(ref))
		// Only the default branch has a local ref after clone. Other branches
		// are available under refs/remotes/origin.
		if errors.Is(err, plumbing.ErrReferenceNotFound) {
			hash, err = repo.ResolveRevision(plumbing.Revision("refs/remotes/origin/" + ref))
		}
		if err != nil {
			return fmt.Errorf("resolve git ref %q: %w", ref, err)
		}
		worktree, err := repo.Worktree()
		if err != nil {
			return fmt.Errorf("open git worktree: %w", err)
		}
		if err := worktree.Checkout(&git.CheckoutOptions{Hash: *hash}); err != nil {
			return fmt.Errorf("git checkout %q: %w", ref, err)
		}
	}
	return nil
}

// WorkingDir returns the absolute root module directory.
func (p *Project) WorkingDir() string { return p.workDir }

// Init initializes the backend, modules, and providers. It must precede Plan,
// Apply, or Destroy. It then selects Config.Workspace when configured, creating
// it if CreateWorkspace is true. Options may include tfexec.BackendConfig.
func (p *Project) Init(ctx context.Context, opts ...tfexec.InitOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if err := p.tf.Init(ctx, opts...); err != nil {
		return fmt.Errorf("terraform init: %w", err)
	}
	if p.workspace != "" {
		return p.selectWorkspace(ctx, p.workspace, p.createWorkspace)
	}
	return nil
}

// Plan reports whether changes are needed and returns the complete plan JSON
// representation. planPath saves the binary plan for ApplyPlan; relative paths
// resolve from WorkingDir. An empty path uses a temporary plan that is removed
// after inspection. Use planPath instead of tfexec.Out in opts. The returned
// plan may contain sensitive values in plaintext.
func (p *Project) Plan(ctx context.Context, planPath string, opts ...tfexec.PlanOption) (bool, *tfjson.Plan, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return false, nil, errors.New("project is closed")
	}
	for _, opt := range opts {
		if _, ok := opt.(*tfexec.OutOption); ok {
			return false, nil, errors.New("provide the plan output path as planPath instead of tfexec.Out")
		}
	}
	if planPath == "" {
		dir, err := os.MkdirTemp("", "terranova-plan-*")
		if err != nil {
			return false, nil, fmt.Errorf("create temporary plan directory: %w", err)
		}
		defer os.RemoveAll(dir)
		planPath = filepath.Join(dir, "plan.tfplan")
	} else if !filepath.IsAbs(planPath) {
		planPath = filepath.Join(p.workDir, planPath)
	}
	if p.varsFile != "" {
		opts = append([]tfexec.PlanOption{tfexec.VarFile(p.varsFile)}, opts...)
	}
	opts = append(opts, tfexec.Out(planPath))
	changed, err := p.tf.Plan(ctx, opts...)
	if err != nil {
		return false, nil, fmt.Errorf("terraform plan: %w", err)
	}
	plan, err := p.tf.ShowPlanFile(ctx, planPath, tfexec.JSONNumber(true))
	if err != nil {
		return changed, nil, fmt.Errorf("terraform show plan: %w", err)
	}
	return changed, plan, nil
}

// Apply applies configuration without an interactive approval prompt.
// To apply a saved plan instead, use ApplyPlan.
func (p *Project) Apply(ctx context.Context, opts ...tfexec.ApplyOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if p.varsFile != "" {
		opts = append([]tfexec.ApplyOption{tfexec.VarFile(p.varsFile)}, opts...)
	}
	if err := p.tf.Apply(ctx, opts...); err != nil {
		return fmt.Errorf("terraform apply: %w", err)
	}
	return nil
}

// ApplyPlan applies exactly a saved plan, whose variables were fixed at planning
// time. Relative plan paths are resolved from WorkingDir.
func (p *Project) ApplyPlan(ctx context.Context, planFile string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if planFile == "" {
		return errors.New("plan file is required")
	}
	if err := p.tf.Apply(ctx, tfexec.DirOrPlan(planFile)); err != nil {
		return fmt.Errorf("terraform apply plan: %w", err)
	}
	return nil
}

// Destroy destroys managed infrastructure without an interactive approval prompt.
func (p *Project) Destroy(ctx context.Context, opts ...tfexec.DestroyOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if p.varsFile != "" {
		opts = append([]tfexec.DestroyOption{tfexec.VarFile(p.varsFile)}, opts...)
	}
	if err := p.tf.Destroy(ctx, opts...); err != nil {
		return fmt.Errorf("terraform destroy: %w", err)
	}
	return nil
}

// Close closes the project for further operations. Cached Terraform binaries,
// the checkout, and state are retained. It is safe to call repeatedly.
func (p *Project) Close() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil
	}
	p.closed = true
	return nil
}
