# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## Which job runs which unit, and why the three run beside each other

`.github/workflows/ci.yaml#envoy-go-build` calls the file, and the file's three jobs run beside each other, each on an `ubuntu-24.04` runner and a Bazel server of its own.
The job envoy-go-build runs the units `envoy-go-build` and `services`, and every step the other two jobs do not.
The job envoy-go-build-production-vet runs two steps: "Vet the production build untagged" (unit `production-vet`, `//packages/envoy:go_vet_production`) and "Check dispatchd-test's OpenAPI documents are generated from the route table" (`bazel build --config=ci --config=testhooks //packages/envoy/cmd/dispatch:dispatch`, then that binary's `openapi --check`).
The job envoy-go-build-vet-darwin runs one: "Vet envoy for darwin, its tagged tests included" (unit `vet-darwin`, `//packages/envoy:go_vet_darwin`).
One Bazel server runs one command at a time, so each step of a job that runs bazel waits for the one before it.
With all four units in envoy-go-build, that job took 1,448 s in run 47984429760 and 1,503 s in run 48001661794, every step passing: the second is past envoy-go-build's 24 minutes (1,440 s).
In the second (job 147264908552) the darwin vet took 671 s, and the untagged vet (262 s) and the OpenAPI check (75 s), 337 s together, ran after it.
That run's steps less those 337 s come to about 1,166 s, inside the 24 minutes, but with the darwin vet's 671 s run after the job's other Bazel steps in its one server; in a job of its own it runs beside them, so the darwin vet runs in a job of its own too.
Less its 671 s as well, they come to about 495 s (1,503 − 337 − 671): an estimate, which no run of this layout has measured yet.
Each of the three jobs carries `if: github.event_name != 'pull_request'`, and `.github/ci/pull-request-held-back.json` names all three under the caller `envoy-go-build`, so a pull request holds back the work of all three, as it held back envoy-go-build's before the split (.github/ci-notes/ci.md#envoy-gos-build-and-checks-held-on-pull-requests).
envoy-go-build-production-vet sets up what its two steps read and nothing else: setup-go and the go-envoy restore for the host `go vet ./...` the vet's target runs, and setup-bazel with envoy-go-build's disk cache, kept per ci.yaml job and runner, and with the host go's GOCACHE, GOMODCACHE and GOROOT exported for the vet.
Its 15 minutes is the two steps' 5.6 minutes twice over and nearly 4 more for that setup and for the first Bazel command's start of the server, which no run of the job has measured yet.
envoy-go-build-vet-darwin sets up what its step reads and nothing else: setup-go, the go-envoy restore for the module cache the host go reads, the go-envoy-darwin-vet restore of the build cache the step's own `GOCACHE` names, and setup-bazel with envoy-go-build's disk cache and the host go's GOCACHE, GOMODCACHE and GOROOT exported, of which the step's `GOCACHE` takes the place of the first.
No step of envoy-go-build reads the go-envoy-darwin-vet entry, so its restore is envoy-go-build-vet-darwin's alone.
On a build machine, the vet of every tag set over the whole module, as the step runs it, took 761 s from a build cache warmed with main's sets, as main's go-envoy-darwin-vet entry is, and 61 s from a build cache that vet had warmed: most of that 761 s is the cache's misses.
No run of the job is measured yet: the estimate, not measured, is the darwin vet's 671 s plus that setup, in which the first Bazel command starts the server.
Its 15 minutes (900 s), beside the vet's 671 s on this runner from main's entry, in job 147264908552, leave 229 s for that setup.
Each of the three jobs ends with its own ci-ok report for envoy-go-build (.github/actions/ci-ok-report): the report posts the failing ci-ok of a merge-group run only for its own job's failure or cancellation, so a failure of envoy-go-build-production-vet or of envoy-go-build-vet-darwin reaches the queue at once only through a report of its own.

## One build for the paired Dispatch checks

Before either check runs, setup-go installs the release that `packages/envoy/go.mod` names with its cache disabled.
The job then restores `go-envoy` into `~/go/pkg/mod` and `~/.cache/go-build`, before any build can write those paths.
`.github/scripts/build-envoy-command.sh` builds `./cmd/architecture-check ./cmd/spec-check` in one ordinary `go build -buildvcs=false -o <directory>/` invocation, using those restored stores.
Go reuses valid cached inputs and compiles shared dependencies once on a miss.
The binaries are under `$RUNNER_TEMP/dispatch-checks/bin`.
The envoy-go-build job restores `go-envoy` only once and saves no entry.
The helper uses the same environment isolation as the standalone actions: `GOWORK=off`, `GOTOOLCHAIN=local`, empty `GOFLAGS`, `GOENV=off`, unset `GOOS` and `GOARCH`, and explicit `GOMODCACHE` and `GOCACHE`.
It passes no build tag, so the paired commands compile untagged.

The `envoy` job of `.github/workflows/ci-caches.yaml` fills `go-envoy` on main, with the module-mode checker inputs that its workspace build of the listener and natsd does not warm (.github/ci-notes/ci-caches.md#what-the-go-envoy-fill-builds-and-why-it-runs-no-vet).
Go checks its own input hashes on every build; a cache miss still runs the same paired build.
No workflow step reuses a check's verdict.

The workflow passes each composite action its own executable through `binary`.
The early setup-go registers the `go` problem matcher, which each action removes before it prints its check's lines; the later setup-go registers it again for the job's other steps.

The standalone actions that other repositories call without `binary` keep their own stores and cache families; ci-caches.yaml fills neither.

## Which steps run in the pool, and in what order

envoy-go-build's tests and its service and helper builds are targets of two Bazel units (`envoy-go-build` and `services`), and each Bazel step runs its unit's reached targets beside each other.
Four commands run in the harness pool, beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check, the pmdoc differential and the migration lint.
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued after the later setup-go and the go-envoy-linux-vet cache lookup, longest first.
The pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry restored before the paired checks.
No pooled command may write a path a later restore extracts into.
The operating-limits link gate, `.github/scripts/check-operating-limits-linked.sh`, runs next as a plain step.
It compares the tracked operating-limit declarations with the packages envoy-dispatch imports, as the host go lists them.
The plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output follows it.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
The link gate, a plain step, finishes before the Bazel steps start, so its refusal stops them.
The pmdoc differential (`--minutes 3`) and the migration lint (`--minutes 3`), which take the same `base` output, are queued right after the base step.
The README guard runs in the file's `readme-guard` job, on a runner of its own (.github/ci-notes/ci.md#why-a-job-of-its-own-guards-the-dispatch-server-readme).
Every step that runs bazel stays a plain step, the public OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
The wait comes before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.

## Which builds the checks compile

The test unit, in envoy-go-build, and `vet-darwin`, in envoy-go-build-vet-darwin, select `--config=testhooks`.
The Darwin target still vets every tag set `go_build_tags.py` generates, including sets without `testhooks` that compile the `!testhooks` twins.
Its generated host-Go flags are the existing exception to the base-tag rule.
`services` builds the production commands untagged, and `production-vet`, in envoy-go-build-production-vet, runs the untagged Linux vet of the module and its tests.
The first `openapi --check`, in envoy-go-build, builds `//packages/envoy/cmd/dispatch:dispatch` untagged and checks the two public documents.
The second, in envoy-go-build-production-vet, builds that same target with `--config=testhooks` and checks the two public documents' entries and the test hooks' entries under `packages/contracts/schemas/dispatch-openapi-test-hooks/`.
The test unit's `//packages/envoy/cmd/dispatch:openapi_check` target (below) builds `:dispatch` under the unit's `--config=testhooks`, so it checks the same three sets of entries as the second step.
The graph's workflow inventory in `.github/scripts/ci-bazel-jobs.test.sh` names the production units and the first OpenAPI step, and refuses a stale exemption or one selecting `testhooks`.
`.github/scripts/ci-bazel-jobs.test.sh#OPENAPI_BAZEL_STEPS` holds each OpenAPI step to its workflow, its job, its name, its directory and its whole script.

## The landed-migration check

The step builds and runs the edited-migrations command with Bazel, then compares the real checkout with the base that `.github/scripts/edited-migrations-base.sh` fetched.
Dispatch uses the statement rule: a landed statement's tokens and its `-- pgmigrate:` directive lines cannot change, even with a `-- replaces:` line.
The broker keeps the replaces rule.
The job's existing step-input target declares the command's Go sources, both stores' migrations and the root Go workspace, so Bazel reaches this step when any of those inputs changes.

## The Bazel targets of two plain steps

Two of the job's plain steps also have a Bazel target each, which the `envoy-go-build` unit runs beside its tests:

- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of the documents. The unit builds it under `--config=testhooks`, so it runs the check of envoy-go-build-production-vet's step, over all three documents. It does not replace this job's untagged step, which checks the two public documents with the production binary.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

Both run sandboxed in a copy of their runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses its result.
The steps stay until the job's checks run as Bazel targets alone.

Packing and Go formatting run only in the harness pool, once per envoy-go-build job; neither has a second Bazel target.
The pack refuses an empty `envoy` row in `.github/go-release-targets.json`, builds each release architecture, writes its `THIRD_PARTY_NOTICES`, then packs and lists its archive.
The format check runs `gofmt -l packages/envoy` from the root and fails when it lists a file.
Its scope includes `packages/envoy/infra`.
