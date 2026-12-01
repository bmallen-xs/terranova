package terranova

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/hashicorp/terraform-exec/tfexec"
)

// Exercise tfexec itself using a process that implements the small CLI surface
// needed here. No downloaded Terraform, providers, or cloud access is required.
func fixture(t *testing.T) (Config, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake Terraform executable uses a POSIX shell")
	}
	dir := t.TempDir()
	log := filepath.Join(dir, "commands")
	binary := filepath.Join(dir, "terraform")
	script := `#!/bin/sh
if [ "$1" = "version" ]; then
  printf '%s\n' '{"terraform_version":"1.9.8","platform":"linux_amd64","provider_selections":{}}'
  exit 0
fi
printf 'command=%s\npwd=%s\nextra=%s\ninherited=%s\n' "$1" "$PWD" "$EXTRA" "$TERRANOVA_TEST_INHERITED" >> "$COMMAND_LOG"
printf 'arg=%s\n' "$@" >> "$COMMAND_LOG"
printf 'provider-cache=%s\n' "$TF_PLUGIN_CACHE_DIR" >> "$COMMAND_LOG"
current=default
if [ -f .test-current ]; then read -r current < .test-current; fi
if [ "$1" = "workspace" ]; then
  for name do :; done
  case "$2" in
    list)
      if [ "$WORKSPACE_LIST_FAIL" = "1" ]; then echo 'backend unavailable' >&2; exit 1; fi
      if [ "$current" = "default" ]; then printf '* default\n'; else printf '  default\n'; fi
      for f in .test-ws-*; do
        [ -f "$f" ] || continue
        ws=${f#.test-ws-}
        if [ "$current" = "$ws" ]; then printf '* %s\n' "$ws"; else printf '  %s\n' "$ws"; fi
      done
      ;;
    show) printf '%s\n' "$current" ;;
    new)
      if [ "$name" = default ] || [ -f ".test-ws-$name" ]; then echo 'workspace exists' >&2; exit 1; fi
      printf '%s\n' "$name" > ".test-ws-$name"
      printf '%s\n' "$name" > .test-current
      ;;
    select)
      if [ "$name" != default ] && [ ! -f ".test-ws-$name" ]; then echo 'workspace missing' >&2; exit 1; fi
      printf '%s\n' "$name" > .test-current
      ;;
    delete)
      if [ "$name" = default ] || [ "$name" = "$current" ]; then echo 'cannot delete workspace' >&2; exit 1; fi
      rm ".test-ws-$name" || exit 1
      ;;
  esac
  exit 0
fi
case "$1" in
  output|show|state)
    if [ "$READ_FAIL" = "1" ]; then echo 'read failed' >&2; exit 1; fi
    case "$1" in
      output) printf '{"workspace":{"sensitive":false,"type":"string","value":"%s"},"secret":{"sensitive":true,"type":"string","value":"hidden"}}\n' "$current" ;;
      show)
        if [ "$#" -gt 3 ]; then
          if [ "$PLAN_SHOW_FAIL" = "1" ]; then echo 'cannot read plan' >&2; exit 1; fi
          printf '{"format_version":"1.2","terraform_version":"1.9.8","planned_values":{"outputs":{"workspace":{"sensitive":false,"type":"string","value":"%s"}}},"output_changes":{"workspace":{"actions":["create"],"after":"%s"}}}\n' "$current" "$current"
        else
          printf '{"format_version":"1.0","terraform_version":"1.9.8","values":{"outputs":{"workspace":{"sensitive":false,"type":"string","value":"%s"}}}}\n' "$current"
        fi
        ;;
      state) printf '{"version":4,"serial":1,"lineage":"test-lineage","outputs":{"workspace":{"type":"string","value":"%s"}}}\n' "$current" ;;
    esac
    exit 0
    ;;
esac
if [ "$1" = "plan" ]; then
  for arg do
    case "$arg" in -out=*) printf 'saved plan\n' > "${arg#-out=}" ;; esac
  done
  exit "${PLAN_EXIT:-2}"
fi
exit 0
`
	if err := os.WriteFile(binary, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dev.tfvars"), []byte("name = \"test\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TERRANOVA_TEST_INHERITED", "kept")
	t.Setenv("TF_PLUGIN_CACHE_DIR", "")
	return Config{WorkingDir: dir, TerraformPath: binary, CacheDir: filepath.Join(dir, "cache"), VarsFile: "dev.tfvars", Env: map[string]string{"COMMAND_LOG": log, "EXTRA": "with spaces=value"}}, log
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestWorkflow(t *testing.T) {
	cfg, log := fixture(t)
	p, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := p.Close(); err != nil {
			t.Error(err)
		}
	})
	// New must snapshot environment overrides, not retain the caller's map.
	cfg.Env["EXTRA"] = "changed"
	ctx := context.Background()
	if err := p.Init(ctx, tfexec.Backend(false)); err != nil {
		t.Fatal(err)
	}
	changed, plan, err := p.Plan(ctx, "saved.tfplan")
	if err != nil || !changed {
		t.Fatalf("Plan = %v, %v", changed, err)
	}
	if plan == nil || plan.PlannedValues.Outputs["workspace"].Value != "default" {
		t.Fatalf("plan JSON = %#v", plan)
	}
	if err := p.Apply(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Destroy(ctx); err != nil {
		t.Fatal(err)
	}
	output := readLog(t, log)
	for _, want := range []string{"command=init", "arg=-backend=false", "command=plan", "arg=-out=" + filepath.Join(p.WorkingDir(), "saved.tfplan"), "command=show", "command=apply", "command=destroy", "arg=-auto-approve", "extra=with spaces=value", "inherited=kept", "pwd=" + p.WorkingDir()} {
		if !strings.Contains(output, want) {
			t.Errorf("missing %q in %s", want, output)
		}
	}
	if n := strings.Count(output, "arg=-var-file="+filepath.Join(cfg.WorkingDir, "dev.tfvars")); n != 3 {
		t.Errorf("vars-file count = %d; want 3", n)
	}
	if err := os.WriteFile(log, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := p.ApplyPlan(ctx, "saved.tfplan"); err != nil {
		t.Fatal(err)
	}
	output = readLog(t, log)
	if strings.Contains(output, "-var-file") || !strings.Contains(output, "arg=saved.tfplan") {
		t.Fatalf("saved plan args: %s", output)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(cfg.WorkingDir, "dev.tfvars")); err != nil {
		t.Fatalf("Close removed checkout: %v", err)
	}
	if err := p.Init(ctx); err == nil {
		t.Fatal("Init after Close succeeded")
	}
}

func TestPlanExitCodes(t *testing.T) {
	for _, code := range []string{"0", "1", "2"} {
		t.Run(code, func(t *testing.T) {
			cfg, log := fixture(t)
			cfg.Env["PLAN_EXIT"] = code
			p, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			changed, plan, err := p.Plan(context.Background(), "")
			if (err != nil) != (code == "1") || changed != (code == "2") {
				t.Fatalf("Plan = %v, %v for exit %s", changed, err, code)
			}
			if (plan == nil) != (code == "1") {
				t.Fatalf("plan JSON = %#v for exit %s", plan, code)
			}
			for _, line := range strings.Split(readLog(t, log), "\n") {
				if path, ok := strings.CutPrefix(line, "arg=-out="); ok {
					if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("temporary plan directory retained: %s, %v", path, err)
					}
				}
			}
		})
	}
}

func TestPlanJSONFailure(t *testing.T) {
	cfg, _ := fixture(t)
	cfg.Env["PLAN_SHOW_FAIL"] = "1"
	p, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	path := filepath.Join(cfg.WorkingDir, "saved.tfplan")
	changed, plan, err := p.Plan(context.Background(), path)
	if !changed || plan != nil || err == nil || !strings.Contains(err.Error(), "terraform show plan") {
		t.Fatalf("Plan = %v, %#v, %v", changed, plan, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("saved plan was removed: %v", err)
	}
	if _, _, err := p.Plan(context.Background(), "", tfexec.Out("other.tfplan")); err == nil {
		t.Fatal("accepted conflicting output option")
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := p.Plan(context.Background(), ""); err == nil {
		t.Fatal("Plan after Close succeeded")
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, name := range []string{"invalid-version", "missing-vars", "escape", "reserved-env", "invalid-env"} {
		t.Run(name, func(t *testing.T) {
			cfg, _ := fixture(t)
			switch name {
			case "invalid-version":
				cfg.TerraformPath = ""
				cfg.TerraformVersion = "invalid"
			case "missing-vars":
				cfg.VarsFile = "missing.tfvars"
			case "escape":
				cfg.SubDir = ".."
			case "reserved-env":
				cfg.Env["TF_CLI_ARGS"] = "-no-color"
			case "invalid-env":
				cfg.Env["INVALID=KEY"] = "value"
			}
			if _, err := New(context.Background(), cfg); err == nil {
				t.Fatal("New accepted invalid config")
			}
		})
	}
}

func TestClone(t *testing.T) {
	t.Chdir(t.TempDir())
	cfg, _ := fixture(t)
	source := cfg.WorkingDir
	repo, err := git.PlainInit(source, false)
	if err != nil {
		t.Fatal(err)
	}
	wt, err := repo.Worktree()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("dev.tfvars"); err != nil {
		t.Fatal(err)
	}
	author := &object.Signature{Name: "Test", Email: "test@example.com", When: time.Now()}
	first, err := wt.Commit("fixture", &git.CommitOptions{Author: author})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.Storer.SetReference(plumbing.NewHashReference(plumbing.NewBranchReferenceName("feature"), first)); err != nil {
		t.Fatal(err)
	}
	if _, err := repo.CreateTag("v1", first, &git.CreateTagOptions{Tagger: author, Message: "first"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(source, "second.txt"), []byte("second"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := wt.Add("second.txt"); err != nil {
		t.Fatal(err)
	}
	second, err := wt.Commit("second", &git.CommitOptions{Author: author})
	if err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"", "HEAD", "feature", "v1", first.String(), first.String()[:10]} {
		t.Run("ref="+ref, func(t *testing.T) {
			destination := filepath.Join(t.TempDir(), "checkout")
			if err := clone(context.Background(), source, ref, destination, nil); err != nil {
				t.Fatal(err)
			}
			cloned, err := git.PlainOpen(destination)
			if err != nil {
				t.Fatal(err)
			}
			head, err := cloned.Head()
			if err != nil {
				t.Fatal(err)
			}
			want := first
			if ref == "" || ref == "HEAD" {
				want = second
			}
			if head.Hash() != want {
				t.Fatalf("HEAD = %s; want %s", head.Hash(), want)
			}
		})
	}
	if err := clone(context.Background(), source, "missing-ref", filepath.Join(t.TempDir(), "checkout"), nil); err == nil {
		t.Fatal("accepted missing ref")
	}
	cfg.RepoURL = source
	cfg.RepoRef = "HEAD"
	cfg.WorkingDir = filepath.Join(t.TempDir(), "checkout")
	p, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(p.WorkingDir(), "dev.tfvars")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(cfg.WorkingDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("created missing requested path instead of default: %v", err)
	}
	cfg.WorkingDir = p.WorkingDir()
	if _, err := New(context.Background(), cfg); err == nil {
		t.Fatal("overwrote existing checkout")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cfg.WorkingDir = filepath.Join(t.TempDir(), "cancelled")
	if _, err := New(ctx, cfg); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled clone: %v", err)
	}
}

func TestGeneratedWorkingDir(t *testing.T) {
	uuidName := regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)
	for _, scenario := range []string{"empty", "missing", "existing"} {
		t.Run(scenario, func(t *testing.T) {
			base := t.TempDir()
			t.Chdir(base)
			cfg, _ := fixture(t)
			cfg.VarsFile = ""
			if scenario == "empty" {
				cfg.WorkingDir = ""
			}
			if scenario == "missing" {
				cfg.WorkingDir = filepath.Join(base, "absent")
			}
			p, err := New(context.Background(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if scenario == "existing" {
				if p.WorkingDir() != cfg.WorkingDir {
					t.Fatalf("existing WorkingDir changed to %s", p.WorkingDir())
				}
			} else {
				if filepath.Dir(p.WorkingDir()) != filepath.Join(base, "workspace") || !uuidName.MatchString(filepath.Base(p.WorkingDir())) {
					t.Fatalf("unexpected generated path: %s", p.WorkingDir())
				}
				second, err := New(context.Background(), cfg)
				if err != nil {
					t.Fatal(err)
				}
				if p.WorkingDir() == second.WorkingDir() {
					t.Fatal("generated WorkingDir is not unique")
				}
				if err := second.Close(); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.Init(context.Background()); err != nil {
				t.Fatal(err)
			}
			if err := p.Close(); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Stat(p.WorkingDir()); err != nil || !info.IsDir() {
				t.Fatalf("working directory not retained: %v", err)
			}
		})
	}
}
