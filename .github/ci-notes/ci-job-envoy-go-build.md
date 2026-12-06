# Notes for the envoy-go-build job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)
[Source context for “The router: every check a pull request or the merge queue runs” copied from ci.md](ci.md#the-router-every-check-a-pull-request-or-the-merge-queue-runs)

The derivations and the history of the `envoy-go-build` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## What the go-envoy-darwin-vet fill builds

go-envoy-darwin-vet holds what envoy-go-build's "Vet envoy for darwin, its tagged tests included"
compiles, the standard library and every package the envoy module builds for darwin/arm64, in a
build cache directory of its own, the GOCACHE that step's env names, so neither this entry nor
go-envoy's carries the other's objects. Restored from nothing, that vet compiled all of it on every
run: 137.9 s of envoy-go-checks job 137308591036 (the vet was envoy-go-checks' step then), 172 s at
the median of 550 pull request runs; on a devbox, 803 s cold against 82 s on a warm cache of 1.7 GB.
Each push fills it again from its newest entry
(.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family). The
envoy-darwin-vet job restores go-envoy first, as envoy-go-build does, for the module cache the vet
reads. The job runs on ubuntu-24.04 alone, the runner envoy-go-build runs on, and its key carries
that runner's architecture as every family's does. A job of its own, so neither this fill nor the
envoy jobs' can stop the other.

## envoy_go_build: envoy's Go build, vet, format, generated-code and migration checks (envoy-go-build)

envoy's Go build, vet, format, generated-code and migration checks (envoy-go-build): the
format, generated-contract and pmdoc checks, the vet of the module as darwin compiles it,
the edited-migrations check, and the build and pack of the envoy commands,
with the tests of internal/dispatch/architecture/notes, internal/runnerlog,
internal/dispatch/specgraph, cmd/architecture-check, cmd/spec-check and cmd/ci-report,
whose one run this is (envoy-go's unit step leaves them out), the architecture-note check over
this repository's own notes through the composite action
.github/actions/architecture-check, and the spec-file check over its .dispatch/spec
through the composite action .github/actions/spec-check. gofmt -l . walks every .go
file under packages/envoy, and
the build step (`go build ./cmd/dispatch ./cmd/listener` and listenerwire's four envoy client
packages, built before the listenerwire step so its clients test reads their export data from the
build cache) and the darwin vet compile packages of that module alone, as the two actions' builds
of their commands do.

The job installs Bun and the workspace for the generated Go contracts check, "Check pmdoc
fixtures are up to date" (including `testdata/engine-answers.json`), and "Compare pmdoc's
reading with the browser editor's". The differential reads pmdoc's Markdown corpus at the base
and head with Go and the editor, and compares the head's display reads with the editor's
read-only engine. It takes the edited-migrations step's base output. Nine nonzero counts fail the
job: regressions, misreads, engine-tree regressions, head panics, head panics in the gate's
re-read, documents newly refused by the writer, engine readings Go's schema refuses, display
readings unlike the read-only engine's, and version readings unlike the editing engine's.
Churn, engine-tree churn, and lost fixed points are reported without failing the job.
The `envoy-go` job, not this job, runs `TestRendererVersionGoldenHoldsTheCorpus`. The test fails
when Go's rendering of a document in `testdata/corpus/*.md` changes, and its message asks for a
`RendererVersion` increase. It hashes no other rendering: not Go's rendering of the engine's tree,
and not `testdata/corpus-display`.
The filter includes the differential script, generator, Go test closure, corpus, editor and
contracts sources, and Bun install inputs.
The job also typechecks every script under `packages/envoy/internal/dispatch/pmdoc/gen`
against the proof editor's committed upstream declarations, which its filter includes.

## envoy_go_build: Those two steps judge the files at the actions' default paths,

Those two steps judge the files at the actions' default paths,
.dispatch/architecture and .dispatch/spec. The pattern names .dispatch whole:
main holds no spec file yet, and check-ci-filters.sh refuses a pattern that
matches no file (its rule 9).

## The router: every check a pull request or the merge queue runs
  * envoy-go-build, whose pack step builds the release's listener archives with no
    CGO_ENABLED, as release-envoy-listener.yaml does on ubuntu-24.04: Go's default turns cgo on
    for a native build and off for a cross build, so only an x86_64 runner builds the release's
    own pair (ci-job-envoy-go-build.yaml says what the arm64 runner built instead);

## Why envoy-go's build and checks come back on every push

envoy-go's build and checks (envoy-go-build: the format and generated-code checks, the vets,
the migration check and the build and pack of the envoy commands), split out so they come back
on every push: no hold term, only its own scope flag,
`fromJSON(needs.changes.outputs.scope || '{}').envoy_go_build && 'true'`.
So a `ci_check` of the format, generated-code, OpenAPI, pmdoc or migration steps
names `envoy-go-build / envoy-go-build`, which runs on every pull request whose paths match,
rather than `envoy-go-checks`, the held-back suite that runs Envoy's script tests and none of those
steps.

## envoy-go-build: envoy's Go build, vet, format, generated-code and migration checks

envoy's Go build, vet, format, generated-code and migration checks: the Go format check, the
generated-code checks, the pmdoc fixture check and differential, the vet of the module as darwin
compiles it, the check that no migration a database may have run is edited, and the build and pack
of the envoy commands. It also runs the tests of internal/dispatch/architecture/notes,
internal/runnerlog, internal/dispatch/specgraph, cmd/architecture-check, cmd/spec-check and
cmd/ci-report, whose one run this is (envoy-go's unit step leaves them out), the architecture-note
check over this repository's own .dispatch/architecture through the composite action
.github/actions/architecture-check, and the spec-file check over its .dispatch/spec through the
composite action .github/actions/spec-check,
both of which other repositories can call. These come back on every push; the slow half, the
envoy-go job (the module's unit tests, the container-backed NATS matrix and the integration
suite), and the script tests, envoy-go-checks, are slow suites
(.github/ci-notes/ci.md#which-lane-a-job-runs-in-the-pull-request-or-the-merge-queue). No
Postgres service: nothing here opens a database. It restores go-envoy rather than
go-envoy-test, the family of the slow half (the test binary of every package of the envoy
module) and of dispatch-browser.yaml's Go-building jobs. It also runs the guard that no CI file
of this repository compares the spec files with the approved spec.

## A cache restore comes before every step that can write a path it names
Two
earlier go commands write elsewhere: envoy-go-build runs the architecture-note and spec-file
actions before its restore of the module cache, and their builds keep module and build caches of
their own under `$RUNNER_TEMP` (.github/scripts/build-envoy-command.sh). 
