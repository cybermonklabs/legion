# Notes for envoy's build and check targets

The envoy-go-build job and its workflow are gone: each of its checks is a Bazel target, which a test
leg of `.github/workflows/ci.yaml` runs wherever a change reaches it
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The comments of
`packages/envoy/BUILD.bazel` that name this file mean the section below.

## The Bazel targets of three former steps

These targets cover three of the job's former steps:

- `//packages/envoy:pack_envoy_binaries` packs and lists the declared listener executables and their `THIRD_PARTY_NOTICES`, one archive per architecture in the `envoy` row of `.github/go-release-targets.json`. Bazel compiles the Linux executables before the test, with cgo enabled for amd64 and disabled for arm64. Packaging runs on x86_64 to match the release's license-discovery environment.
- `//packages/envoy:gofmt` checks formatting in the Envoy Go sources, including the infra module. It runs the Go SDK's `gofmt -l` in a sandbox and fails if it lists a file.
- `//packages/envoy/cmd/dispatch:openapi_check` is a `go_test_part` that runs `TestOpenAPICommand` against the production Dispatch binary and both OpenAPI documents produced by Bazel. It checks the emitted bytes and checks the exit status and diff for stale or missing files. It uses no database.
  The `targets` job uses `.github/scripts/check-dispatch-openapi-tracking.sh` to refuse checked-in documents and fragments.
  To generate both documents in a checkout, run `bun run gen:api` in `packages/contracts`.

These targets use declared runfiles in a sandbox, so Bazel can reuse results when their inputs do not change.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` supplies their sources and module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
The target's `data` must not include the compiled `//packages/envoy/infra/core` or `//packages/envoy/infra/gcp` libraries: the tests do not read their archives, and those edges make Bazel compile cloud providers.
