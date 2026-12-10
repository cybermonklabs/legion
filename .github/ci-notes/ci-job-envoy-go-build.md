# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which steps run in the pool, and in what order

The job's tests and darwin vet are targets of the `envoy-go-build` Bazel unit; its service and helper builds are targets of the `services` unit.
Three commands are steps of no Bazel unit, and the job queues them through the harness pool, so that they run beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check and the pmdoc differential (the first two also have a Bazel target each, [below](#the-bazel-targets-of-three-plain-steps)).
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued right after the go-envoy and go-envoy-darwin-vet cache restores, longest first: the pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry, and no pooled command may write a path a restore extracts into.
The pmdoc differential (`--minutes 3`) is queued right after the plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
Every step that runs bazel stays a plain step, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.
The full root contracts check replaces the separate Go-generation and OpenAPI snapshot checks (`.github/workflows/ci-job-contracts.yaml`).
The pmdoc typecheck generates its own inputs in its Bazel runtime.

## Why the darwin vet is a target of the envoy-go-build unit

The `envoy-go-build` unit runs `//packages/envoy:go_vet_darwin` beside its tests in one `bazel test` invocation.
One Bazel server runs one command at a time, so a separate vet step would wait for the tests and add its time to theirs.
The job keeps its 15-minute limit.

The first unit's step sets `GO_VET_DARWIN_GOCACHE` to `${{ runner.temp }}/go-build-darwin` and passes it with `--test_env=GO_VET_DARWIN_GOCACHE`.
The macro uses that directory as GOCACHE for its tag listing and vets only (`bazel/go/defs.bzl#go_vet_darwin`).
The job restores it from go-envoy-darwin-vet (.github/ci-notes/ci-caches.md#what-the-go-envoy-darwin-vet-fill-builds).
The unit's other host-go targets keep the normal GOCACHE from go-envoy, since the step does not override GOCACHE for the whole invocation.
When the variable is unset, the macro leaves GOCACHE unchanged, as the daemon's and envoy-infra's darwin vets require.

The macro's optional `timeout` argument defaults to `"long"`; envoy's call sets it to `"eternal"`.
The step passes `--test_timeout=600,600,600,1800`: short, moderate and long tests keep 600 s, including `//packages/envoy:pack_envoy_binaries`, while the vet, the unit's only eternal test, keeps 1800 s.

## The Bazel targets of three plain steps

Three of the job's plain or pooled steps also have a Bazel target each, which the `envoy-go-build` unit runs beside its tests:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the host go builds `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES`, and tar packs and lists the archive, which the target keeps among its test outputs.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l packages/envoy` from the root, failing when it lists a file. Its scope holds `packages/envoy/infra`, so it also ports the format check of envoy-infra-build (`.github/workflows/ci-job-envoy-infra-go.yaml`).
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

The first two run in the checkout with the host tools (`step_test`); the last runs sandboxed in a copy of its runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses its result.
The steps stay until the job's checks run as Bazel targets alone.
