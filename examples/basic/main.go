// The basic example runs the public terraform-null-resource project.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"

	"github.com/bmallen-xs/terranova"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx); err != nil {
		log.Print(err)
		os.Exit(1)
	}
}

func run(ctx context.Context) (err error) {
	action := flag.String("action", "plan", "Terraform action: plan, apply, destroy, outputs, state, or state-pull")
	workspace := flag.String("workspace", "", "workspace to select after init (default: current workspace)")
	createWorkspace := flag.Bool("create-workspace", false, "create the requested workspace if missing")
	dir := flag.String("dir", "", "existing checkout directory (default: workspace/<uuid>)")
	version := flag.String("terraform-version", "", "Terraform release to install (default: latest stable)")
	binary := flag.String("terraform-path", "", "existing Terraform executable instead of downloading")
	cacheDir := flag.String("cache-dir", ".cache", "Terraform executable and provider cache directory")
	varsFile := flag.String("vars-file", "", "optional vars file, absolute or relative to the checkout")
	env := make(map[string]string)
	flag.Func("env", "extra Terraform environment variable KEY=VALUE (repeatable)", func(entry string) error {
		key, value, ok := strings.Cut(entry, "=")
		if !ok || key == "" {
			return fmt.Errorf("expected KEY=VALUE")
		}
		env[key] = value
		return nil
	})
	flag.Parse()
	switch *action {
	case "plan", "apply", "destroy", "outputs", "state", "state-pull":
	default:
		return fmt.Errorf("unknown action %q: choose plan, apply, destroy, outputs, state, or state-pull", *action)
	}
	cfg := terranova.Config{
		WorkingDir:       *dir,
		TerraformVersion: *version,
		TerraformPath:    *binary,
		CacheDir:         *cacheDir,
		VarsFile:         *varsFile,
		Workspace:        *workspace,
		CreateWorkspace:  *createWorkspace,
		Env:              env,
		Stdout:           os.Stdout,
		Stderr:           os.Stderr,
	}
	// Keep command diagnostics on stderr for actions that emit JSON to stdout.
	if *action == "outputs" || *action == "state" || *action == "state-pull" {
		cfg.Stdout = nil
	}
	// Preserve and reopen the checkout on later runs, including destroy.
	if _, err := os.Stat(*dir); errors.Is(err, os.ErrNotExist) {
		cfg.RepoURL = "https://github.com/hashicorp-dev-advocates/terraform-null-resource.git"
		cfg.RepoRef = "main"
	} else if err != nil {
		return fmt.Errorf("check checkout: %w", err)
	}
	project, err := terranova.New(ctx, cfg)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, project.Close()) }()
	log.Printf("working directory: %s", project.WorkingDir())
	if err := project.Init(ctx); err != nil {
		return err
	}
	switch *action {
	case "destroy":
		return project.Destroy(ctx)
	case "outputs":
		outputs, err := project.Outputs(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(outputs)
	case "state":
		state, err := project.State(ctx)
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(state)
	case "state-pull":
		state, err := project.StatePull(ctx)
		if err != nil {
			return err
		}
		_, err = fmt.Fprint(os.Stdout, state)
		return err
	}
	changed, plan, err := project.Plan(ctx, "basic.tfplan")
	if err != nil {
		return err
	}
	if *action == "apply" && changed {
		return project.ApplyPlan(ctx, "basic.tfplan")
	}
	log.Printf("plan complete; changes needed: %t", changed)
	return json.NewEncoder(os.Stdout).Encode(plan)
}
