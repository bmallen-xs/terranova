// The apply-outputs example applies a project directly and prints its outputs.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"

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
	cfg := terranova.Config{
		RepoURL:          "https://github.com/bmallen-xs/Example-Terraform.git",
		RepoRef:          "nobackend",
		WorkingDir:       "checkouts/apply-outputs",
		SubDir:           "",
		TerraformVersion: "", // Empty selects the latest stable release.
		TerraformPath:    "", // Set to use an existing executable.
		CacheDir:         ".cache",
		VarsFile:         "",
		Workspace:        "", // Empty preserves the current workspace.
		CreateWorkspace:  false,
		// Reserve stdout for the final JSON output. Terraform progress and
		// diagnostics, including apply output, go to stderr.
		Stdout: os.Stderr,
		Stderr: os.Stderr,
	}
	// Reuse the existing checkout and its state on subsequent runs.
	if _, err := os.Stat(cfg.WorkingDir); err == nil {
		cfg.RepoURL = ""
		cfg.RepoRef = ""
	} else if !errors.Is(err, os.ErrNotExist) {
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
	if err := project.Apply(ctx); err != nil {
		return err
	}
	outputs, err := project.Outputs(ctx)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	return encoder.Encode(outputs)
}
