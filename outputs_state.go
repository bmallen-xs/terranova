package terranova

import (
	"context"
	"errors"
	"fmt"

	"github.com/hashicorp/terraform-exec/tfexec"
	tfjson "github.com/hashicorp/terraform-json"
)

// Outputs reads root-module outputs from the current workspace's state. Each
// value includes its JSON type, JSON value, and sensitive flag. Sensitive values
// are returned in full, as with terraform output -json.
func (p *Project) Outputs(ctx context.Context, opts ...tfexec.OutputOption) (map[string]tfexec.OutputMeta, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("project is closed")
	}
	outputs, err := p.tf.Output(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("terraform output: %w", err)
	}
	return outputs, nil
}

// State reads the current workspace's state as Terraform's structured show JSON
// representation. This representation is for inspection, not restoring state.
// It may contain sensitive values. Provider schemas may require Init first.
func (p *Project) State(ctx context.Context, opts ...tfexec.ShowOption) (*tfjson.State, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("project is closed")
	}
	state, err := p.tf.Show(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("terraform show state: %w", err)
	}
	return state, nil
}

// StatePull reads the current workspace's raw state snapshot from its backend.
// Unlike State, this retains the state file's serial, lineage, and raw format.
// The returned JSON may contain sensitive values.
func (p *Project) StatePull(ctx context.Context, opts ...tfexec.StatePullOption) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return "", errors.New("project is closed")
	}
	state, err := p.tf.StatePull(ctx, opts...)
	if err != nil {
		return "", fmt.Errorf("terraform state pull: %w", err)
	}
	return state, nil
}
