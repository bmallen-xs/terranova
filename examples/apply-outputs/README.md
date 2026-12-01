# Apply and outputs

Initializes a Terraform project, applies it directly, and prints its outputs as
JSON. Apply runs without an interactive approval prompt. Terraform handles its
own planning during apply; this example makes no separate `Plan` call.

Run from the terranova repository root:

```sh
go run ./examples/apply-outputs
```

When the configured `WorkingDir` does not exist, the example clones
`hashicorp-dev-advocates/terraform-null-resource` into a new `workspace/<uuid>`
directory and logs its absolute path. Set `WorkingDir` in the config to that
existing path on later runs to reuse the checkout and state. That repository
declares no root outputs, so its output JSON is `{}`. To see values,
edit `terranova.Config` in `main.go` to use a project that declares Terraform
`output` blocks. Set `WorkingDir` to an existing project, or change `RepoURL` and
`WorkingDir` to clone another repository. Empty or nonexistent directories use a
new `workspace/<uuid>` destination.

Each output includes `value`, `type`, and `sensitive`, matching
`terraform output -json`. Sensitive outputs are included in plaintext. JSON goes
to stdout; Terraform progress and diagnostics go to stderr, so you can capture it:

```sh
go run ./examples/apply-outputs > outputs.json
```

All settings are defined directly in `terranova.Config` in `main.go`. Set
`VarsFile`, `SubDir`, `Workspace`, and `CreateWorkspace` there as needed. Provider
credentials and other environment variables are inherited from the process.

Terraform defaults to the latest stable release and is retained in `.cache` with
checksum validation on reuse. Set `TerraformVersion` to pin a release, or
`TerraformPath` to use an installed executable. `CacheDir` controls both the
executable cache and the provider cache under `providers/`. Both are retained and
reused across projects; provider caching also works with `TerraformPath`. Set
`CacheDir` to choose a different cache root. Requires Go 1.25.8+.

The example retains infrastructure, state, the checkout, and cached binaries.
