# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.

## One build for the paired Dispatch checks

Before either check runs, setup-go installs the release that `packages/envoy/go.mod` names with its cache disabled.
The job then restores `go-envoy` into `~/go/pkg/mod` and `~/.cache/go-build`, before any build can write those paths.
`.github/scripts/build-envoy-command.sh` builds `./cmd/architecture-check ./cmd/spec-check` in one ordinary `go build -buildvcs=false -o <directory>/` invocation, using those restored stores.
Go reuses valid cached inputs and compiles shared dependencies once on a miss.
The binaries are under `$RUNNER_TEMP/dispatch-checks/bin`.
The job restores `go-envoy` only once and saves no entry.
The helper uses the same environment isolation as the standalone actions: `GOWORK=off`, `GOTOOLCHAIN=local`, empty `GOFLAGS`, `GOENV=off`, unset `GOOS` and `GOARCH`, and explicit `GOMODCACHE` and `GOCACHE`.

The `envoy` job of `.github/workflows/ci-caches.yaml` fills `go-envoy` on main, with the module-mode checker inputs that its workspace build of the listener and natsd does not warm (.github/ci-notes/ci-caches.md#what-the-go-envoy-fill-builds-and-why-it-runs-no-vet).
Go checks its own input hashes on every build; a cache miss still runs the same paired build.
No workflow step reuses a check's verdict.

The workflow passes each composite action its own executable through `binary`.
The early setup-go registers the `go` problem matcher, which each action removes before it prints its check's lines; the later setup-go registers it again for the job's other steps.

The standalone actions that other repositories call without `binary` keep their own stores and cache families; ci-caches.yaml fills neither.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its darwin vet are the targets of its three Bazel units (`envoy-go-build`, `services` and `vet-darwin`), and each Bazel step runs its unit's reached targets beside each other.
Four commands run in the harness pool, beside each other and beside the Bazel steps: the pack of the release's listener archives, the format check, the pmdoc differential and the migration lint (the first two also have a Bazel target each, [below](#the-bazel-targets-of-four-plain-steps)).
Each is the body of an exported shell function, `pooled_<entry>`, that `bash -e -c` runs where its script is more than one command.
The pack and the format check are queued after the remaining go-envoy-darwin-vet and go-envoy-linux-vet cache steps, longest first.
The pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry restored before the paired checks.
No pooled command may write a path a later restore extracts into.
The operating-limits link gate, `.github/scripts/check-operating-limits-linked.sh`, runs next as a plain step.
It compares the tracked operating-limit declarations with the packages envoy-dispatch imports, as the host go lists them.
The plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output follows it.
That step fetches with a depth, which no pooled command does, and a pooled command cannot write `GITHUB_OUTPUT`.
The link gate, a plain step, finishes before the Bazel steps start, so its refusal stops them.
The pmdoc differential (`--minutes 3`) and the migration lint (`--minutes 3`), which take the same `base` output, are queued right after the base step.
The README guard is not this job's: it runs in the file's second job, `readme-guard`, on a runner of its own.
Every step that runs bazel stays a plain step, the OpenAPI check, the spec-check guard and the edited-migrations check among them: one Bazel server runs one command at a time, so a pooled bazel command would wait for the Bazel step running beside it rather than run with it.
The edited-migrations check would stay a plain step anyway: its admission read fetches main with `--unshallow`, which no pooled command does ([below](#the-owner-check-of-added-dispatch-migrations)).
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

## The owner check of added Dispatch migrations

The edited-migrations check also judges each Dispatch up migration the head adds: its `-- owner:` line, the owner rules and, for a drop, rename or retype, a contract line that names a release.
It runs each added migration it judges on a scratch database, a copy of the base's migrated set on a Postgres whose role is a superuser.
So the step starts a container of the services' image, `.github/ci-images.yaml`'s pgvector-textsearch row, which preloads the pg_textsearch the base's migrations create, only where `git diff` of the base and the head adds an up migration under `packages/envoy/internal/dispatch/store/migrations`, and passes its URL with `--postgres`.
A head that adds none needs no server, and the step starts none.
Each object carries its owner's role as its PostgreSQL owner, each migration runs as its owner's role, one statement at a time, and each rule reads the object a name resolves to, and its owner, in that migration's session.
The owner check is default-deny: it refuses a statement kind, an `ALTER TABLE` subtype or a call of a volatile built-in that no rule reads, and a `cascade`, `drop owned` and `reassign owned`.
An added migration may not change, or grant or revoke privileges on, another owner's object; after each statement the check compares the definition catalogs with their rows before it and refuses a change to another owner's object that no rule admitted.

A pull request opened before `main` first held `packages/envoy/sqlcheck/rules.go` keeps its own added up migrations out of the owner check: `.github/scripts/dispatch-lint-admission.sh added` reads the pull request's number, its `created_at` and its added files with the job token, which needs `pull-requests: read` (ci.yaml grants it), and the check logs each migration it leaves out with the pull request's number.
The script logs the cutoff and the creation time it reads, and admits nothing when it cannot read them.

`dispatch-two-builds` runs the same command with `--contract-tags` against its service's Postgres to read the releases the added migrations' contract lines name, and runs the two-build suite against each.
