# Notes for envoy's build and check targets

The envoy-go-build job and its workflow are gone: each of its checks is a Bazel target, which a test
leg of `.github/workflows/ci.yaml` runs wherever a change reaches it
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The comments of
`packages/envoy/BUILD.bazel` that name this file mean the section below.

## The Bazel targets of four former steps

Four of the job's steps are a Bazel target each, as the step ran:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the declared Go SDK and module proxy (the `go` tool) build `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES` with the declared go-licenses (the `go_licenses` tool), and tar packs and lists the archive, which the target keeps among its test outputs. It runs in the tree of its declared files (`source_tree`), in the sandbox. It is tagged `x86_64`: only an x86_64 runner builds the release's own pair, as release-envoy-listener.yaml builds it on ubuntu-24.04, since Go turns cgo on for a native build and off for a cross build.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l` of packages/envoy, failing when it lists a file, with the SDK's gofmt (the `gofmt` tool, built from the source of the SDK go.work selects) in the tree of the module's declared Go files (`source_tree` over `:gofmt_files`, every `*.go` file of the module's tree, so an edit to another file leaves it cached), in the sandbox. That tree holds `packages/envoy/infra`, so it also holds the infra module's format, which `//packages/envoy/infra/scripts:gofmt` also checks alone.
- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of both documents.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

All four run in the sandbox, so a run whose inputs did not change reuses their result: the first two in the tree of their declared files (`source_tree`), the last two in a copy of their runfiles (`//bazel/sh:harness.sh`).

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory, with the declared Go SDK and module proxy in the tree of its declared files (`source_tree`).
`//packages/envoy/infra:tree` supplies their sources and module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups, and the target's `listed_go_srcs` the sources of the envoy module's packages they import.
The target's `data` must not include the compiled `//packages/envoy/infra/core` or `//packages/envoy/infra/gcp` libraries: the tests do not read their archives, and those edges make Bazel compile cloud providers.
