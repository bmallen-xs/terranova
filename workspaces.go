package terranova

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-exec/tfexec"
)

// WorkspaceList returns available workspaces and the current workspace's name.
func (p *Project) WorkspaceList(ctx context.Context) ([]string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, "", errors.New("project is closed")
	}
	workspaces, current, err := p.tf.WorkspaceList(ctx)
	if err != nil {
		return nil, "", fmt.Errorf("terraform workspace list: %w", err)
	}
	return workspaces, current, nil
}

// WorkspaceShow returns the current workspace's name.
func (p *Project) WorkspaceShow(ctx context.Context) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", errors.New("project is closed")
	}
	workspace, err := p.tf.WorkspaceShow(ctx)
	if err != nil {
		return "", fmt.Errorf("terraform workspace show: %w", err)
	}
	return workspace, nil
}

// WorkspaceNew creates and selects a workspace. Init must be called first.
func (p *Project) WorkspaceNew(ctx context.Context, name string, opts ...tfexec.WorkspaceNewCmdOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if err := validateWorkspaceName(name); err != nil {
		return err
	}
	if err := p.tf.WorkspaceNew(ctx, name, opts...); err != nil {
		return fmt.Errorf("terraform workspace new %q: %w", name, err)
	}
	return nil
}

// WorkspaceSelect switches to an existing workspace. Subsequent operations use
// that workspace until it is switched again. Init reapplies Config.Workspace.
func (p *Project) WorkspaceSelect(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if err := validateWorkspaceName(name); err != nil {
		return err
	}
	return p.selectWorkspace(ctx, name, false)
}

// WorkspaceSelectOrNew selects a workspace, creating it only if it is absent
// from a successful workspace listing. Other backend errors are propagated.
func (p *Project) WorkspaceSelectOrNew(ctx context.Context, name string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if err := validateWorkspaceName(name); err != nil {
		return err
	}
	return p.selectWorkspace(ctx, name, true)
}

// WorkspaceDelete deletes a workspace. Terraform rejects deleting the current
// or default workspace and, unless tfexec.Force(true) is used, nonempty state.
func (p *Project) WorkspaceDelete(ctx context.Context, name string, opts ...tfexec.WorkspaceDeleteCmdOption) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return errors.New("project is closed")
	}
	if err := validateWorkspaceName(name); err != nil {
		return err
	}
	if err := p.tf.WorkspaceDelete(ctx, name, opts...); err != nil {
		return fmt.Errorf("terraform workspace delete %q: %w", name, err)
	}
	return nil
}

// selectWorkspace requires p.mu to be held.
func (p *Project) selectWorkspace(ctx context.Context, name string, create bool) error {
	if create {
		workspaces, _, err := p.tf.WorkspaceList(ctx)
		if err != nil {
			return fmt.Errorf("terraform workspace list: %w", err)
		}
		exists := false
		for _, workspace := range workspaces {
			if workspace == name {
				exists = true
				break
			}
		}
		if !exists {
			if err := p.tf.WorkspaceNew(ctx, name); err != nil {
				return fmt.Errorf("terraform workspace new %q: %w", name, err)
			}
			return nil
		}
	}
	if err := p.tf.WorkspaceSelect(ctx, name); err != nil {
		return fmt.Errorf("terraform workspace select %q: %w", name, err)
	}
	return nil
}

func validateWorkspaceName(name string) error {
	// Terraform validates the remaining workspace naming rules. Reject empty
	// names and option-like arguments before passing them to the CLI.
	if strings.TrimSpace(name) == "" || strings.HasPrefix(name, "-") || strings.ContainsRune(name, '\x00') {
		return fmt.Errorf("invalid workspace name %q", name)
	}
	return nil
}
