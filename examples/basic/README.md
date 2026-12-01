# Basic example

Uses [terraform-null-resource](https://github.com/hashicorp-dev-advocates/terraform-null-resource).
Requires Go 1.25.8+ (or automatic Go toolchain downloads). hc-install v0.9.4
includes the renewed HashiCorp signing key needed for verified Terraform downloads.

Run these commands from the terranova repository root:

```sh
go run ./examples/basic
go run ./examples/basic -dir workspace/UUID_FROM_LOG -action apply
go run ./examples/basic -dir workspace/UUID_FROM_LOG -action destroy
```

Replace `workspace/UUID_FROM_LOG` with the working directory logged by the first run.

Select or create a workspace and inspect its outputs and state:

```sh
go run ./examples/basic -dir workspace/UUID_FROM_LOG -workspace development -create-workspace -action apply
go run ./examples/basic -dir workspace/UUID_FROM_LOG -workspace development -action outputs
go run ./examples/basic -dir workspace/UUID_FROM_LOG -workspace development -action state
go run ./examples/basic -dir workspace/UUID_FROM_LOG -workspace development -action state-pull
```

`outputs` emits root-module outputs as JSON with value, type, and sensitive flags.
`state` emits structured inspection JSON; `state-pull` emits the raw backend state
snapshot. These actions initialize the project and select the requested workspace
without planning or applying. JSON goes to stdout and diagnostics to stderr.
The JSON may contain sensitive values. Omitting `-workspace` preserves the current
selection. Missing workspaces fail unless `-create-workspace` is set.

The default action runs init and plan and prints the structured plan JSON.
The binary plan remains at `basic.tfplan` inside the checkout. Apply creates and applies a saved plan;
destroy runs init and destroys the managed resources. Apply and destroy execute
without interactive approval.

Without an existing `-dir`, each run clones the repository's `main` branch into a
new `workspace/<uuid>` directory and logs its absolute path. To reuse its state on
later runs, pass that existing directory with `-dir`:

```sh
go run ./examples/basic -action apply
go run ./examples/basic -dir workspace/UUID_FROM_LOG -action outputs
go run ./examples/basic -dir workspace/UUID_FROM_LOG -action destroy
```

Replace `workspace/UUID_FROM_LOG` with the actual generated path. The checkout
remains after destroy. The latest stable Terraform version is resolved
on each run and downloaded only when absent from the cache (default: `.cache`).
Each run checks the cached binary's SHA-256 before reuse. Network access is needed
for latest-version discovery, the initial clone, uncached Terraform downloads,
and provider installation.

Use `-terraform-path /path/to/terraform` to use an installed binary, or select a
release with `-terraform-version 1.9.8`. Use `-dir` to select an existing checkout;
a nonexistent path also falls back to a new `workspace/<uuid>` directory.
Use `-cache-dir ./cache` to choose the shared executable and provider cache root.
Providers are retained under `providers/` and reused across project directories.
The versioned binary, checksum, and providers remain after the program exits.

Optional variable files and extra environment variables:

```sh
go run ./examples/basic -vars-file /absolute/path/to/inputs.tfvars -env CHECKPOINT_DISABLE=1
```

Relative vars-file paths are resolved within the checkout. Supply only variables
declared by the upstream project. Repeat `-env KEY=VALUE` for additional variables;
the library also inherits the process environment. tfexec-reserved variables are
rejected as described in the library README.
