# Notes for envoy's build and check targets

The envoy-go-build job and its workflow are gone: each of its checks is a Bazel target, which a test
leg of `.github/workflows/ci.yaml` runs wherever a change reaches it
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The comments of
`packages/envoy/BUILD.bazel` that name this file mean the section below.

## The Bazel targets of three former steps

Three of the job's steps are a Bazel target each, as the step ran:

- `//packages/envoy:pack_envoy_binaries` packs and lists the declared listener executables and their `THIRD_PARTY_NOTICES`, one archive per architecture in the `envoy` row of `.github/go-release-targets.json`. Bazel compiles the Linux executables before the test, with cgo enabled for amd64 and disabled for arm64. Packaging runs on x86_64 to match the release's license-discovery environment.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l` of packages/envoy, failing when it lists a file, with the SDK's gofmt (the `gofmt` tool, built from the source of the SDK go.work selects) in the tree of the module's declared Go files (`source_tree` over `:gofmt_files`, every `*.go` file of the module's tree, so an edit to another file leaves it cached), in the sandbox. That tree holds `packages/envoy/infra`, so it also holds the infra module's format, which `//packages/envoy/infra/scripts:gofmt` also checks alone.
- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of both documents.

These targets use declared runfiles in a sandbox, so Bazel can reuse results when their inputs do not change.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` supplies their sources and module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
The target's `data` must not include the compiled `//packages/envoy/infra/core` or `//packages/envoy/infra/gcp` libraries: the tests do not read their archives, and those edges make Bazel compile cloud providers.
