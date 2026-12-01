# terranova

A Go library for running Terraform projects from Git using
[terraform-exec/tfexec](https://pkg.go.dev/github.com/hashicorp/terraform-exec/tfexec)
and [hc-install/releases](https://pkg.go.dev/github.com/hashicorp/hc-install/releases).
Requires Go 1.25.8+. Repository cloning uses
[go-git](https://github.com/go-git/go-git); HTTPS and SSH cloning do not require a
Git executable. go-git's local file transport may invoke Git helper binaries.

See [examples/basic](examples/basic) for a runnable example using
`hashicorp-dev-advocates/terraform-null-resource`.
For direct apply followed by JSON outputs, see [examples/apply-outputs](examples/apply-outputs).

```go
package main

import (
    "context"
    "log"
    "os"

    "github.com/bmallen/terranova"
)

func main() {
    ctx := context.Background()
    project, err := terranova.New(ctx, terranova.Config{
        RepoURL:          "https://github.com/your-org/infrastructure.git",
        RepoRef:          "main", // branch, tag, or commit; optional
        WorkingDir:       "", // defaults to workspace/<uuid>
        SubDir:           "terraform", // optional root module within the repo
        TerraformVersion: "1.9.8", // optional; omit to use the latest stable release
        VarsFile:         "production.tfvars", // optional, relative to SubDir
        Env: map[string]string{
            "AWS_PROFILE": "production",
            "AWS_REGION":  "us-east-1",
        },
        Stdout: os.Stdout,
        Stderr: os.Stderr,
    })
    if err != nil { log.Fatal(err) }
    defer func() {
        if err := project.Close(); err != nil { log.Print(err) }
    }()

    if err := project.Init(ctx); err != nil { log.Print(err); return }
    changed, plan, err := project.Plan(ctx, "deployment.tfplan")
    if err != nil { log.Print(err); return }
    _ = plan // *terraform-json.Plan; inspect changes or encode as JSON
    if changed {
        if err := project.ApplyPlan(ctx, "deployment.tfplan"); err != nil {
            log.Print(err)
            return
        }
    }

    // Alternatively, apply configuration directly: project.Apply(ctx).
    // To tear down infrastructure when intended: project.Destroy(ctx).
}
```

If `WorkingDir` is empty or its path does not exist, the library uses a unique
`workspace/<uuid>` directory under the process working directory. It clones
`RepoURL` there, or creates an empty directory if no repository is configured.
An existing `WorkingDir` is preserved; cloning into an existing directory is
rejected. Other filesystem errors are reported instead of selecting a fallback.
`project.WorkingDir()` returns the resolved absolute root module path, including
`SubDir` when configured. Generated directories and state persist after `Close`.
To reopen one, set `WorkingDir` to the returned path, omit `RepoURL`, and leave
`SubDir` empty. The filesystem directory `workspace/` is independent of Terraform
CLI workspaces selected with `Config.Workspace`.

Omit `RepoURL` and set an existing `WorkingDir` to use an already pulled checkout. Set
`TerraformPath` to an existing executable to skip the download. Set an exact
`TerraformVersion` to pin a release, or omit it to use the latest stable release.
Latest-version discovery queries HashiCorp on each setup and excludes prereleases
and enterprise builds. It requires network access even when binaries are cached;
pin a cached version for offline use. The resolved version uses the same cache
and checksum verification as an explicitly pinned version.
`Config.CacheDir` retains both Terraform executables and providers, defaulting to
`os.UserCacheDir()/terranova/terraform`. Executable entries are separated by OS, architecture,
and version, for example `linux_amd64/1.9.8/terraform-1.9.8` (with `.exe` on Windows).
On the first download hc-install verifies the release archive checksum and its
signature. The library records the extracted executable's SHA-256 in a `.sha256`
sidecar and checks it before each reuse, including offline reuse. This detects
binary corruption; the local checksum is not a separately signed release manifest.
A missing or mismatched checksum stops setup without executing or overwriting the
entry. Move the invalid version directory aside or select a fresh cache directory
to download it again. Explicit `TerraformPath` executables bypass executable
caching and checksum validation; provider caching remains enabled.

Providers are stored in `CacheDir/providers`. The library creates this directory
and passes its absolute path through `TF_PLUGIN_CACHE_DIR` before running
Terraform, so projects with different working directories reuse the same cache.
An explicit `Env["TF_PLUGIN_CACHE_DIR"]` or inherited nonempty value overrides the
provider cache location; relative overrides resolve from the process working
directory. Terraform manages provider versions and validates cached packages
against `.terraform.lock.hcl`. Keep that lock file to preserve expected checksums.
Initialization may still query the provider registry for metadata. Terraform's
provider cache is not guaranteed concurrency safe; serialize `Init` calls sharing
the cache across projects and processes. Both caches are retained after `Close`.

Set `RepoAuth` to a go-git `transport.AuthMethod` for private repositories, such as
`http.BasicAuth` for HTTPS tokens or `ssh.PublicKeys` for SSH keys. SSH can also use
the default SSH agent. Git CLI credential helpers are not invoked. Cloning fetches
the ordinary repository refs; submodules are not initialized automatically.

`VarsFile` accepts an absolute path or a path relative to the Terraform root module.
It is supplied to plan, direct apply, and destroy. Saved plans already contain
their variable values, so `ApplyPlan` does not pass a vars file. Native tfexec
options are accepted by `Init`, `Plan`, `Apply`, and `Destroy`, for example
`tfexec.BackendConfig("bucket=state-bucket")` or `tfexec.Var("name=example")`.

`Plan(ctx, planPath, options...)` returns `(changed, *terraform-json.Plan, error)`.
The plan contains the complete structured result of `terraform show -json`,
including planned values and resource/output changes. Encode it with
`json.Marshal` or `json.NewEncoder`. A nonempty `planPath` retains the binary plan
for `ApplyPlan`; an empty path uses a temporary file removed after inspection.
Use this path argument instead of `tfexec.Out`. Plan JSON can contain sensitive
values in plaintext. No-change plans also return plan JSON. If planning succeeds
but JSON inspection fails, `changed` is retained and the plan is nil with an error.

`Env` adds to the inherited process environment without changing `os.Environ`.
Explicit variables reserved by tfexec (including `TF_VAR_*` and `TF_CLI_ARGS*`)
are rejected. Inherited reserved variables are removed. Supply Terraform input
variables with `VarsFile` or `tfexec.Var` options instead.

Apply and destroy execute without interactive approval. Callers decide when to
invoke them. Operations accept cancellation through `context.Context` and are
serialized per project instance. Do not use multiple instances on one checkout.

`Close` prevents further operations on that project instance and retains cached
Terraform binaries, the checkout, saved plans, and state. Failed setup also
preserves a cloned checkout. Reopen that checkout without `RepoURL` to retry.
Use a persistent directory or a remote backend to retain state across runs.

Read outputs and state after initialization (and usually after apply):

```go
outputs, err := project.Outputs(ctx) // map[string]tfexec.OutputMeta
if err != nil { return err }
for name, output := range outputs {
    // Value and Type are json.RawMessage; decode Value into your Go type.
    if !output.Sensitive { fmt.Printf("%s = %s\n", name, output.Value) }
}
state, err := project.State(ctx) // *terraform-json.State, from show -json
if err != nil { return err }
_ = state.Values // resources and outputs for inspection
snapshot, err := project.StatePull(ctx) // raw backend state JSON
if err != nil { return err }
_ = snapshot // includes raw state format, serial, and lineage
```

Outputs and both state representations may contain sensitive values in plaintext.
`State` is Terraform's inspection representation, not a restorable state file;
`StatePull` returns the raw snapshot. Reads use the current workspace and accept
native tfexec options. No vars file is passed to these read operations.

Set `Config.Workspace` to select a workspace after each successful `Init`.
Set `Config.CreateWorkspace: true` to create it when absent; otherwise a missing
workspace returns an error. Leaving `Workspace` empty preserves the checkout's
current selection. `New` does not select or create workspaces before initialization.

```go
// Alternatively manage workspaces explicitly after Init:
err := project.WorkspaceSelectOrNew(ctx, "development")
if err != nil { return err }
names, current, err := project.WorkspaceList(ctx)
if err != nil { return err }
_, _ = names, current
// WorkspaceNew(ctx, name) creates and selects; WorkspaceSelect(ctx, name)
// selects an existing workspace. WorkspaceShow(ctx) returns its name.
// WorkspaceDelete(ctx, name) deletes an inactive workspace; Terraform protects
// nonempty state unless you explicitly supply tfexec.Force(true).
```

All subsequent operations use the selected workspace, including outputs, state,
plan, apply, and destroy. Explicit workspace changes last until another switch or
`Init`, which reapplies a configured workspace. These are Terraform CLI workspaces
and require a backend that supports them. Separate calls are individually serialized;
avoid sharing a project across concurrent workflows that switch workspaces.

Run `go test -race ./...` and `go vet ./...` for verification. Tests use a fake
Terraform executable and a local Git repository, without provisioning resources.
Set `TERRANOVA_TEST_TERRAFORM` to an installed Terraform path to also run the
provider-free workspace and state integration test in a temporary directory.
