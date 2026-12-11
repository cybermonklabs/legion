# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## One build for the paired Dispatch checks

Before either check runs, setup-go installs the release that `packages/envoy/go.mod` names with its cache disabled.
The job then restores `go-envoy` into `~/go/pkg/mod` and `~/.cache/go-build`, before any build can write those paths.
`.github/scripts/build-envoy-command.sh` builds `./cmd/architecture-check ./cmd/spec-check` in one ordinary `go build -buildvcs=false -o <directory>/` invocation, using those restored stores.
Go reuses valid cached inputs and compiles shared dependencies once on a miss.
The binaries are under `$RUNNER_TEMP/dispatch-checks/bin`.
The job restores `go-envoy` only once and saves no entry.
The helper uses the same environment isolation as the standalone actions: `GOWORK=off`, `GOTOOLCHAIN=local`, empty `GOFLAGS`, `GOENV=off`, unset `GOOS` and `GOARCH`, and explicit `GOMODCACHE` and `GOCACHE`.

The `envoy` job of `.github/workflows/ci-caches.yaml` fills `go-envoy` on main.
Its x64 leg builds the paired checkers through that same helper, after the restore and working-set `begin` and before working-set `end` and the save.
This keeps the module-mode checker inputs alongside the existing workspace-mode listener and natsd inputs.
The producer saves `go-envoy-${{ runner.os }}-${{ runner.arch }}-go${{ steps.setup-go.outputs.go-version }}-${{ github.sha }}` from `~/go/pkg/mod` and `~/.cache/go-build`.
The consumer restores those same paths with the same key without the commit suffix, and falls back to the prefix `go-envoy-<os>-<arch>-`.
Go checks its own input hashes on every build; a cache miss still runs the same paired build.
No workflow step reuses a check's verdict: both actions run their checker after every successful paired build.

The workflow passes each composite action its own executable through `binary`.
Each action skips Go setup, cache restore/save and compilation, but still removes the `go` matcher before it prints the check's lines.
The checks remain separate steps with the same arguments, count outputs, stdout handling and failure statuses.
Their count-reading steps still follow them, and a refused tree still stops the job before its later checks.
The job's later setup-go adds the Go problem matcher back for its other steps.

Without `binary`, each standalone action still installs or checks its own Go, restores its own caches, builds its one package through the same helper and runs its check.
Those actions keep their separate stores and cache families for other repositories; ci-caches.yaml fills neither standalone family.

The helper has four callers:

- `.github/workflows/ci-job-envoy-go-build.yaml` builds both commands with the restored `go-envoy` stores.

- `.github/actions/architecture-check/check.sh` in `build` mode builds architecture-check with `$RUNNER_TEMP/architecture-check/mod` and `$RUNNER_TEMP/architecture-check/build`.

- `.github/actions/spec-check/check.sh` in `build` mode builds spec-check with `$RUNNER_TEMP/spec-check/mod` and `$RUNNER_TEMP/spec-check/build`.

- `.github/workflows/ci-caches.yaml` warms both commands with the `go-envoy` stores on x64.
  It calls the helper so it matches the consumer's module-mode build without copying the helper's settings.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its darwin vet are the targets of its three Bazel units (`envoy-go-build`, `services` and `vet-darwin`), and each Bazel step runs its unit's reached targets beside each other.
Four commands run in the harness pool, beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check, the pmdoc differential and the migration lint (the first two also have a Bazel target each, [below](#the-bazel-targets-of-four-plain-steps)).
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued after the remaining go-envoy-darwin-vet and go-envoy-linux-vet cache steps, longest first.
The pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry restored before the paired checks.
No pooled command may write a path a later restore extracts into.
The operating-limits link gate, `.github/scripts/check-operating-limits-linked.sh`, runs next as a plain step.
It compares the tracked operating-limit declarations with the packages envoy-dispatch imports, as the host go lists them.
The plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output follows it.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
The link gate, a plain step, finishes before the Bazel steps start, so its refusal stops them.
The pmdoc differential (`--minutes 3`) and the migration lint (`--minutes 3`), which take the same `base` output, are queued right after the base step.
The README guard is not this job's: it runs in the file's second job, `readme-guard`, on a runner of its own (.github/ci-notes/ci.md#why-a-job-of-its-own-guards-the-dispatch-server-readme).
Every step that runs bazel stays a plain step, the OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## The Bazel targets of four plain steps

Four of the job's plain or pooled steps also have a Bazel target each, which the `envoy-go-build` unit runs beside its tests:

- `//packages/envoy:pack_envoy_binaries` is "Pack envoy binaries": for each architecture that the `envoy` row of `.github/go-release-targets.json` lists, the host go builds `./cmd/listener`, the notices script (`scripts/go-third-party-notices.sh`) writes its `THIRD_PARTY_NOTICES`, and tar packs and lists the archive, which the target keeps among its test outputs.
- `//packages/envoy:gofmt` is "Check Go formatting": `gofmt -l packages/envoy` from the root, failing when it lists a file. Its scope holds `packages/envoy/infra`, so it also ports the format check of envoy-infra-build (`.github/workflows/ci-job-envoy-infra-go.yaml`).
- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of both documents.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

The first two run in the checkout with the host tools (`step_test`); the last two run sandboxed in a copy of their runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses their result.
The steps stay until the job's checks run as Bazel targets alone.
