# Notes for envoy's build and check targets

The envoy-go-build job and its workflow are gone: each of its checks is a Bazel target, which a test
leg of `.github/workflows/ci.yaml` runs wherever a change reaches it
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The comments of
`packages/envoy/BUILD.bazel` that name this file mean the section below.

## The Bazel targets of four former steps

Four of the job's steps are a Bazel target each, as the step ran:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the host go builds `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES`, and tar packs and lists the archive, which the target keeps among its test outputs. It is tagged `x86_64`: only an x86_64 runner builds the release's own pair, as release-envoy-listener.yaml builds it on ubuntu-24.04, since Go turns cgo on for a native build and off for a cross build.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l` of packages/envoy, failing when it lists a file, with the SDK's gofmt (the `gofmt` tool, built from the source of the SDK go.work selects) in the tree of the module's declared Go files (`source_tree` over `:gofmt_files`, every `*.go` file of the module's tree, so an edit to another file leaves it cached), in the sandbox. That tree holds `packages/envoy/infra`, so it also holds the infra module's format, which `//packages/envoy/infra/scripts:gofmt` also checks alone.
- `//packages/envoy/cmd/dispatch:openapi_check` runs the Dispatch binary against both OpenAPI documents produced by Bazel and checks that it rejects missing and changed files.
  The `targets` job uses `.github/scripts/check-dispatch-openapi-tracking.sh` to refuse checked-in documents and fragments.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

The first two run in the checkout with the host tools (`step_test`); the last two run sandboxed in a copy of their runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses their result.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` supplies their sources and module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
The target's `data` must not include the compiled `//packages/envoy/infra/core` or `//packages/envoy/infra/gcp` libraries: the tests do not read their archives, and those edges make Bazel compile cloud providers.
