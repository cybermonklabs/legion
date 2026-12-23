# Notes for envoy's build and check targets

The envoy-go-build job and its workflow are gone: each of its checks is a Bazel target, which a test
leg of `.github/workflows/ci.yaml` runs wherever a change reaches it
([graph selection](ci-job-targets.md#graph-selection-and-partitioning)). The comments of
`packages/envoy/BUILD.bazel` that name this file mean the section below.

## The Bazel targets of four former steps

These targets cover four of the job's former steps:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the host go builds `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES`, and tar packs and lists the archive, which the target keeps among its test outputs. It is tagged `x86_64`: only an x86_64 runner builds the release's own pair, as release-envoy-listener.yaml builds it on ubuntu-24.04, since Go turns cgo on for a native build and off for a cross build.
- `//packages/envoy:gofmt` is a suite of `envoy_gofmt_test` targets, one per Bazel package with Go files under `packages/envoy`, including the infra module. Each runs the Go SDK's `gofmt -l` in a sandboxed source tree and fails if it lists a file.
- `//packages/envoy/cmd/dispatch:openapi_check` is a `go_test_part` that runs `TestOpenAPICommand` against the production Dispatch binary and both OpenAPI documents produced by Bazel. It checks the emitted bytes and checks the exit status and diff for stale or missing files. It uses no database.
  The `targets` job uses `.github/scripts/check-dispatch-openapi-tracking.sh` to refuse checked-in documents and fragments.
  To generate both documents in a checkout, run `bun run gen:api` in `packages/contracts`.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

Packing runs in the checkout with host tools (`step_test`). The formatting and OpenAPI checks run in sandboxes, and the repository guard runs in a sandboxed copy of its runfiles (`//bazel/sh:harness.sh`). Bazel can reuse those three checks' results when their declared inputs do not change.

## The infra import checks read sources, not compiled providers

`//packages/envoy/infra/internal/textcheck:textcheck_test` runs host `go list -deps -f {{.ImportPath}}` for `./core` and `./gcp` from the infra module directory.
`//packages/envoy/infra:tree` supplies their sources and module metadata through the infra package's `all_files` and the `core:all_files` and `gcp:all_files` filegroups.
The target's `data` must not include the compiled `//packages/envoy/infra/core` or `//packages/envoy/infra/gcp` libraries: the tests do not read their archives, and those edges make Bazel compile cloud providers.
