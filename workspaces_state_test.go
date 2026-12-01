package terranova

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-exec/tfexec"
)

func TestWorkspacesAndState(t *testing.T) {
	cfg, log := fixture(t)
	cfg.Workspace, cfg.CreateWorkspace = "dev", true
	p, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := context.Background()
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if err := p.Init(ctx); err != nil {
		t.Fatalf("repeated Init: %v", err)
	}
	if n := strings.Count(readLog(t, log), "arg=new\n"); n != 1 {
		t.Fatalf("workspace creation count = %d", n)
	}
	if name, err := p.WorkspaceShow(ctx); err != nil || name != "dev" {
		t.Fatalf("current = %q, %v", name, err)
	}
	list, current, err := p.WorkspaceList(ctx)
	if err != nil || len(list) != 2 || current != "dev" {
		t.Fatalf("workspaces = %v, %q, %v", list, current, err)
	}
	outputs, err := p.Outputs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(outputs["workspace"].Value) != `"dev"` || !outputs["secret"].Sensitive || string(outputs["secret"].Value) != `"hidden"` {
		t.Fatalf("outputs = %#v", outputs)
	}
	state, err := p.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if state.Values.Outputs["workspace"].Value != "dev" {
		t.Fatalf("state = %#v", state)
	}
	raw, err := p.StatePull(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var snapshot struct {
		Serial  int
		Lineage string
	}
	if err := json.Unmarshal([]byte(raw), &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.Serial != 1 || snapshot.Lineage != "test-lineage" {
		t.Fatalf("raw state = %s", raw)
	}
	if err := p.WorkspaceNew(ctx, "qa", tfexec.Lock(false)); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceSelect(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceDelete(ctx, "qa"); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceSelect(ctx, "missing"); err == nil {
		t.Fatal("selected absent workspace")
	}
	if err := p.WorkspaceSelectOrNew(ctx, "prod"); err != nil {
		t.Fatal(err)
	}
	outputs, err = p.Outputs(ctx)
	if err != nil || string(outputs["workspace"].Value) != `"prod"` {
		t.Fatalf("outputs after switching = %v, %v", outputs, err)
	}
	if err := p.WorkspaceDelete(ctx, "prod"); err == nil {
		t.Fatal("deleted current workspace")
	}
	if err := p.WorkspaceSelectOrNew(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceSelect(ctx, "default"); err != nil {
		t.Fatal(err)
	}
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if name, err := p.WorkspaceShow(ctx); err != nil || name != "dev" {
		t.Fatalf("Init did not reselect configured workspace: %q, %v", name, err)
	}
	if err := p.Close(); err != nil {
		t.Fatal(err)
	}
	for name, call := range map[string]func() error{
		"outputs":       func() error { _, err := p.Outputs(ctx); return err },
		"state":         func() error { _, err := p.State(ctx); return err },
		"state-pull":    func() error { _, err := p.StatePull(ctx); return err },
		"list":          func() error { _, _, err := p.WorkspaceList(ctx); return err },
		"show":          func() error { _, err := p.WorkspaceShow(ctx); return err },
		"new":           func() error { return p.WorkspaceNew(ctx, "x") },
		"select":        func() error { return p.WorkspaceSelect(ctx, "dev") },
		"select-or-new": func() error { return p.WorkspaceSelectOrNew(ctx, "x") },
		"delete":        func() error { return p.WorkspaceDelete(ctx, "dev") },
	} {
		if err := call(); err == nil || !strings.Contains(err.Error(), "project is closed") {
			t.Errorf("%s after Close: %v", name, err)
		}
	}
}

func TestWorkspaceSetupErrors(t *testing.T) {
	ctx := context.Background()
	for _, scenario := range []string{"missing", "backend-error", "no-name", "option-name"} {
		t.Run(scenario, func(t *testing.T) {
			cfg, log := fixture(t)
			cfg.Workspace = "missing"
			switch scenario {
			case "backend-error":
				cfg.CreateWorkspace = true
				cfg.Env["WORKSPACE_LIST_FAIL"] = "1"
			case "no-name":
				cfg.Workspace = ""
				cfg.CreateWorkspace = true
			case "option-name":
				cfg.Workspace = "-help"
			}
			p, err := New(ctx, cfg)
			if scenario == "no-name" || scenario == "option-name" {
				if err == nil {
					_ = p.Close()
					t.Fatal("accepted invalid workspace config")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer p.Close()
			if err := p.Init(ctx); err == nil {
				t.Fatal("Init ignored workspace error")
			}
			if strings.Contains(readLog(t, log), "arg=new\n") {
				t.Fatal("created workspace after failed backend listing")
			}
		})
	}
}

func TestOutputAndStateErrors(t *testing.T) {
	cfg, _ := fixture(t)
	cfg.Env["READ_FAIL"] = "1"
	p, err := New(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	if _, err := p.Outputs(context.Background()); err == nil {
		t.Fatal("Outputs ignored failure")
	}
	if _, err := p.State(context.Background()); err == nil {
		t.Fatal("State ignored failure")
	}
	if _, err := p.StatePull(context.Background()); err == nil {
		t.Fatal("StatePull ignored failure")
	}
}

// Optional integration check using a previously installed Terraform executable.
// The configuration has only an output and needs no providers or network access.
func TestWorkspaceStateIntegration(t *testing.T) {
	binary := os.Getenv("TERRANOVA_TEST_TERRAFORM")
	if binary == "" {
		t.Skip("set TERRANOVA_TEST_TERRAFORM to run against Terraform")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "main.tf"), []byte(`output "workspace" { value = terraform.workspace }`), 0600); err != nil {
		t.Fatal(err)
	}
	p, err := New(context.Background(), Config{WorkingDir: dir, CacheDir: filepath.Join(dir, "cache"), TerraformPath: binary, Workspace: "dev", CreateWorkspace: true})
	if err != nil {
		t.Fatal(err)
	}
	defer p.Close()
	ctx := context.Background()
	if err := p.Init(ctx); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dev", "qa"} {
		if err := p.WorkspaceSelectOrNew(ctx, name); err != nil {
			t.Fatal(err)
		}
		changed, plan, err := p.Plan(ctx, "")
		if err != nil {
			t.Fatal(err)
		}
		if !changed || plan.PlannedValues.Outputs["workspace"].Value != name {
			t.Fatalf("plan for %s = %v, %#v", name, changed, plan)
		}
		if err := p.Apply(ctx); err != nil {
			t.Fatal(err)
		}
		changed, plan, err = p.Plan(ctx, "saved.tfplan")
		if err != nil {
			t.Fatal(err)
		}
		if changed || plan == nil {
			t.Fatalf("no-change plan = %v, %#v", changed, plan)
		}
		if err := p.ApplyPlan(ctx, "saved.tfplan"); err != nil {
			t.Fatal(err)
		}
		out, err := p.Outputs(ctx)
		if err != nil || string(out["workspace"].Value) != `"`+name+`"` {
			t.Fatalf("outputs for %s = %v, %v", name, out, err)
		}
		state, err := p.State(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if state.Values.Outputs["workspace"].Value != name {
			t.Fatalf("state workspace = %v", state.Values.Outputs)
		}
		raw, err := p.StatePull(ctx)
		if err != nil || !json.Valid([]byte(raw)) {
			t.Fatalf("raw state = %q, %v", raw, err)
		}
	}
	if err := p.WorkspaceSelect(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	out, err := p.Outputs(ctx)
	if err != nil || string(out["workspace"].Value) != `"dev"` {
		t.Fatalf("dev state was not retained: %v, %v", out, err)
	}
	if err := p.WorkspaceNew(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceSelect(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if err := p.WorkspaceDelete(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	list, current, err := p.WorkspaceList(ctx)
	if err != nil || len(list) != 3 || current != "dev" {
		t.Fatalf("workspaces = %v, %q, %v", list, current, err)
	}
	if name, err := p.WorkspaceShow(ctx); err != nil || name != "dev" {
		t.Fatalf("current = %q, %v", name, err)
	}
}
