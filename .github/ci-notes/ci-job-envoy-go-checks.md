# Notes for the envoy-go-checks job's workflow

The derivations behind the budgets of `.github/workflows/ci-job-envoy-go-checks.yaml` that point
into this file with `# why:` lines, as `.github/ci-notes/README.md` says. Each value's own
arithmetic and fit stay beside its key in the workflow file. `envoy-go-checks` and `envoy-go-build`
share this file because `ci.yaml` calls 45 unique reusable workflows (including
`ci-job-download-retry.yaml`), against `.github/scripts/check-workflow-files.sh#CALL_LIMIT` (46);
a separate file for `envoy-go-build` would spend the last call that limit leaves
(`.github/ci-notes/ci.md#two-jobs-that-call-one-file`).

<a id="the-two-steps-whose-scripts-the-gate-does-not-read"></a>

## The two steps whose scripts retry a download of their own

Two steps of this file start a download retried inside a script outside `.github/scripts/`, and
each budget is derived by hand.
Each budget is the script's retry arithmetic beside the time its own work is given, and the next
whole minute above that sum (the Budgets note of `.github/ci-budgets.md`). For the pack step that
time is its measured duration, the slowest of its 53 runs in the 60 successful ci.yaml runs
created from 2026-11-21T06:57Z to 08:12Z, when both steps were the one envoy-go-checks job's and
each ran its script itself; for the cluster harness it is the bound its part has in the harness
pool, below.

- `Test loadtest/cluster/cluster.sh … and compare nats.yaml with a fresh render`, a step of the
  envoy-go-checks job, queues the part of `packages/envoy/loadtest/cluster/cluster.test.sh` named
  `units` in the harness pool (.github/ci-notes/ci.md#the-harness-pool): the step returns at once, the
  part runs beside the job's other entries, and the step "Wait for the script harnesses and
  judge them" waits for it. Main's #6104 split that harness into twelve parts, each a pool entry
  of its own, and `units` is the part that renders nats.yaml: it runs
  `packages/envoy/loadtest/cluster/render-nats.sh` twice. Its refused-chart case stops before
  any fetch, and its fresh render runs the helm the job's install-helm step put on PATH; only
  where that helm does not answer the version that render-nats.sh pins in `HELM` does it make the
  script's one retried fetch, `go install` of helm through `.github/scripts/ci-retry.sh` at the
  180 s module bound plus five-second kill grace, 5 x (180 + 5) + 150 = 1075 s, which this budget prices as the part's worst
  case; the chart is the vendored archive and the images are pinned from the committed render,
  so nothing else of it reaches the network. Main's #5040 gave the whole harness 15 minutes,
  above the 525.0 s it took at most beside the job's other harnesses in the 8 newest green
  merge-group jobs of 2026-11-26 (139990699341 to 140036455206, as main's #5040 read them), and
  main's #6104 keeps those 15 minutes, 900 s, for each part to end a hang; the cases of `units`
  took 36.3 s at most and 16.4 s at the median in the four green merge-group runs of 2026-11-27
  that change read. The fetch's ladder alone, 1075 s, would overrun those 900 s, so
  900 + 1075 = 1975 s -> 33 min, which the step hands the pool as the part's own bound,
  `start --minutes 33`: the pool bounds an entry from its own start as a step's timeout-minutes
  bounded the step, and a timeout-minutes on a step that only queues would bound the queueing
  alone. The step keeps main's command, which passes the pool's HARNESS_POOL_DEADLINE_MS, the
  part's start plus its bound less 30 s, on to the suite as LEGION_PROOF_DEADLINE_MS, so the
  suite's waits give up 30 s before the pool stops it.
- `Pack envoy binaries`, a step of the envoy-go-build job, runs `scripts/go-third-party-notices.sh`
  once per release architecture. The script installs go-licenses through the same helper at the
  same bound, 1075 s, and only where `$tool` is not already executable; the tool's directory is
  named by the go-licenses version and the host's Go version, not by the GOOS or GOARCH the
  packages target, so the second call finds the first call's build and fetches nothing, and the
  step waits for one ladder. That step measured 37 s at most (the same job), so
  37 + 1075 = 1112 s -> 19 min. Main's #7133 queues the step's script in the harness pool, so its
  limit is the entry's own bound, `start --minutes`, as the `units` part's is.

Both jobs keep `main`'s limits (`envoy-go-checks`: 33 minutes; `envoy-go-build`: 24 minutes;
`.github/ci-budgets.md#the-budgets-note`), and each retried step takes its limit by that note's step
rule: its arithmetic where it fits inside its job's limit less other measured work, else the most
that fits, never below its floor. `envoy-go-build`'s workspace install takes its floor, its 7-day
maximum of 10 s (job 145299097006) plus the 429.5 s ladder of a Bun install -> 8 minutes, the same
8 minutes that fit inside 24 minutes less the job's other work of up to 927 s (15m27s, its longest
run).

## Why the services build comes before the listenerwire step

envoy-go-build's step "Build envoy services". The services, and the four envoy packages whose
listener calls listenerwire's clients test type-checks (its //ci:builds line): the test's go list
-deps -export reads the export data of their closure, so this build writes that data into the
build cache first, for this target and these flags, and the test step after it reads it rather
than compiling it.

## The base the edited-migrations check compares with

envoy-go-build's step "Write the migration base the edited-migrations check, migration lint and
pmdoc differential compare with", and the step "Check that no migration a database may have
run is edited without its replaces line". A migration a database may already have run must keep
its identity, or accept
what such a database records of it, its first identity, the base's text and every identity and
text the base's replaces lines name, in `-- replaces:` lines that begin with the base's, in their
order, then one naming the base's file itself: each runner refuses a database whose version table
records what its file does not accept (internal/pgmigrate, Reconcile), so an edit of an applied
file, a comment included, is caught here, before any database boots it. The base is what this
run's tree lands onto, and .github/scripts/edited-migrations-base.sh picks it, fetches it into
this checkout, which is one commit deep, and prints it. On a pull request it is the first parent
of the commit the run checked out, the pull request's merge commit. In the merge queue it is
main's commit under the group, the merge base of the group's head with main, and not the head of
the group ahead, so a group checks the migrations of every entry ahead of it too
(.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
On the bypass check's dispatch at main's tip after a push the queue never tested, which can carry
several commits, it is the commit main pointed at before that push (migration-base), and a
dispatch on main that names none fails here rather than compare the tip with its parent alone. On
a dispatch of any other branch that names none, it is the branch's merge base with main. On
ci.yaml's daily scheduled run it is the first parent of main's tip, as on any event but a
dispatch and a merge group. A push whose `before` is the all-zero commit, or a commit GitHub no
longer serves, fails the base's fetch, so the check fails closed: an operator then dispatches the
run again by hand with a base GitHub serves, the newest commit of main the queue tested before the
push, as
`gh workflow run ci.yaml --ref main -f migration-base=<that commit>`. The assignment of the base
is a line of its own, so under bash -e the script's exit, 2 included, is the step's. The step
writes the base to its `base` output, which the edited-migrations check and the pmdoc differential
read. The check's command is built and then run, not run through `go run`, which turns its exit 2,
a check that could not be taken, into an exit 1.

## The pmdoc differential and the modules it builds

envoy-go-build's step "Compare pmdoc's reading with the browser editor's" runs
`packages/envoy/internal/dispatch/pmdoc/gen/differential.sh`: Go's reading of pmdoc's corpus
against the browser editor's, the base against the head, and the head's display reads against the
editor's read-only engine. A nonzero GATE count fails the step. It runs in envoy-go-build because
Bun is installed there and the migration-base step fetches the base and passes it as its
`base` output. Both builds compile pmdoc and its dependencies cold, and GOWORK=off makes each use
packages/envoy's own module versions, which differ from the workspace's (golang.org/x/sys,
google.golang.org/grpc and others stand lower in packages/envoy/go.mod than in
packages/daemon/go.mod, and the workspace selects the higher). The differential took 48 s on two
CPUs; 3 minutes leaves room for the two cold compiles on a slower runner (main's #6801).

The job's step "Download the Go modules this job builds" fetches the workspace's versions, so the
differential's builds would fetch the modules at packages/envoy's own versions inside its
`go test -c`, which no retry covers. The step "Download the Go modules the pmdoc differential
builds", just before it, fetches them first through `.github/scripts/ci-retry.sh` at the module
bound (the Retries note of `.github/ci-budgets.md`): `GOWORK=off go mod download` in packages/envoy
for the head, and the same over the base's packages/envoy/go.mod and go.sum, which `git archive`
takes from the base the migration-base step fetched, for the base build. Each is one ladder of
5 x (180 + 5) + 150 = 1075 s, giving 2 x 1075 = 2150 s -> 36 min as the step's
own arithmetic; in `envoy-go-build` (which keeps `main`'s 24-minute limit), the step is cut to
8 minutes, the most that fits inside 24 minutes less the job's other work of up to 927 s (15m27s,
its longest run).

## The darwin vet and its build cache

envoy-go-build's step "Vet envoy for darwin, its tagged tests included" vets every package of the
module, its tests included, as macOS compiles it: the agent-secrets command ships for darwin
(.github/agent-secrets-client-targets.json), and a file with no build constraint that uses a
symbol only a `//go:build linux` file defines compiles on this runner and nowhere else. The vet
runs once per tag set .github/scripts/go_build_tags.py reads off the module's own build
constraints, so a file under a tag that lands later, or under a negated one, is vetted too rather
than passed over in silence. One darwin architecture is enough: no file of the module tells amd64
from arm64 on darwin. Its objects go to a build cache of their own, the GOCACHE in the step's
env, which the go-envoy-darwin-vet family holds (.github/workflows/ci-caches.yaml fills it again
on every push to main): restored from nothing, the vet compiled the standard library and every
dependency for darwin on every run, 137.9 s of job 137308591036 and 172 s at the median of 550
pull request runs. It is kept out of go-envoy, whose entry every envoy job downloads.

## envoy-go-build's runner and its limit

envoy-go-build runs on ubuntu-24.04, the runner release-envoy-listener.yaml builds the release's
listener archives on. The pack step builds those archives as the release does, with no
CGO_ENABLED, and Go turns cgo on for a native build where gcc is present and off for a cross build:
on this runner that gives the release's own pair, an amd64 listener linked against glibc and a
static arm64 one. On ubuntu-24.04-arm the same step built the reverse pair (measured on run
44082892660's artifact), so a failure of the release's build mode would pass the pull request and
fail the release after the merge. The job therefore stays on the x86_64 pool, which changes
nothing a release ships.

The paired checks and release builds share go-envoy's module and build stores, and
.github/workflows/ci-caches.yaml fills their build inputs on main. The job restores go-envoy once,
before the paired build (.github/ci-notes/ci-job-envoy-go-build.md#one-build-for-the-paired-dispatch-checks):
restoring later would overwrite its work and unpack over read-only module sources. Broad changes
to shared Envoy packages took 12m41s to 15m27s, and the longest run reached the old 15-minute job
limit. Bazel tests took 177-249 s and darwin vet took 449-543 s. Half again 15m27s rounds up to
24 minutes, leaving room for the pmdoc differential's 3-minute limit.

## The two composite actions that check the notes and the spec files

envoy-go-build's step "Check this repository's architecture notes with the composite action" runs
the composite action other repositories call over this repository's own .dispatch/architecture
(its default path), given the binary the step "Build the architecture-check and spec-check
commands together" made (`binary`), so the action skips its own Go setup, cache restore and save,
and build (.github/ci-notes/ci-job-envoy-go-build.md#one-build-for-the-paired-dispatch-checks).
What it still runs is exercised here before another repository relies on it: its removal of
setup-go's `go` problem matcher, its path resolved against the workspace, and its count output,
which the next step reads. It runs before the job's later setup-go, which adds setup-go's `go`
problem matcher back for every later step of the job. The checkout removes the problem matcher it
adds before it ends, and the action removes the one the early setup-go added, so no matcher reads
the check's lines (README.md, "What the runner reads from the check's lines"). A refused note set
fails the job before its other checks run.

The step "Check this repository's spec files with the composite action" runs the spec-file action
over this repository's own .dispatch/spec (its default path) for the same reasons and in the same
place, with the spec-check binary of the same build. Main holds no spec file yet, so the directory
does not exist and allow-empty reads it as the empty tree; a pull request that adds a spec file is
judged by every rule. A refused tree fails the job before its other checks run.

Given a binary, neither action fetches anything, so neither step has a retry budget. The paired
build step makes the one fetch: `.github/scripts/build-envoy-command.sh` fetches the modules both
commands load through `.github/scripts/ci-retry.sh` at the module bound,
5 x (180 + 5) + 150 = 1075 s, before one go build of both. Beside it the step's own retry
arithmetic counts the two commands' fetches and builds as they were measured apart: the 13 s the
architecture-check action took with its own Go download on a cache miss in run 43553309875, and the
47 s the fetch and the build of spec-check took on empty caches in a 2-CPU pod (9 s and 38 s, that
script's header), so 1075 + 13 + 47 = 1135 s -> 19 min. The step is cut to 8 minutes, the most that
fits inside envoy-go-build's 24 minutes less the job's other work of up to 927 s (15m27s, its
longest run). Its floor is under that:
the step took 3 s in job 149951304892, on the pull request that added it, and that run with the
188.9 s ladder of a Go module download gives 4 minutes.

## The checks of envoy-go-build that need no database

"Check the web app's display-tree fixture is up to date": the fixture the web app's view tests
draw (pmdoc/web_fixtures_test.go). A corpus text whose display reading changed and a fixture
nobody regenerated fails here rather than leaving a view's test asserting against a stale tree.
This is the one run of that test, `TestWebDisplayFixture`, and of
`TestTheWebFixtureFindsItsFilesFromAnyDirectory`, which stats the same file: without `--check` the
first writes the fixture instead of checking it. Both names are listed in `WEB_FIXTURE`
(`packages/envoy/internal/dispatch/pmdoc/BUILD.bazel`, run by
`//packages/envoy/internal/dispatch/pmdoc:pmdoc_web_fixture_test`), and `envoy-go`'s native unit
leg (`.github/workflows/ci-job-envoy-go.yaml`) skips both names in its `-skip` regex.

"Test pmdoc's tables in a build without inlining": pmdoc's readers on tables in a build made
without inlining, the mode of every debugger build. The table tests read through the block
reader, and the display fixture test reads the display corpus, whose tables go through the display
reader. goldmark builds both readers while pmdoc's package variables are initialized, and it calls
into pmdoc there through the goldmark.Extender interface (lazyAwareTable.Extend,
internal/dispatch/pmdoc/table.go), which Go's initialization order does not look through. So a
reader that copied a variable of pmdoc there could be handed nil in a build without inlining,
where inlining set the same variable at link time in every other build: each table then failed to
read in the first build and read in the second. No other step builds pmdoc without inlining.

"Test the listener's wire package, its clients and wirecheck": `listenerwire`'s tests and
`internal/wirecheck`'s need no database, and `listenerwire`'s clients test type-checks the daemon's
listener clients, so both run in `envoy-go-build`'s Bazel unit
(`//packages/envoy/listenerwire:listenerwire_test` and
`//packages/envoy/internal/wirecheck:wirecheck_test`). `envoy-go`'s native unit legs leave both
packages out: `.github/go-legs.yaml` lists both under `elsewhere: envoy-go-build`, and
`.github/scripts/go_legs.py` validates the native package partition in `.github/go-legs.yaml`.

"Check that no CI file of this repository compares the spec files": no CI job compares the spec
files with the approved spec, since R2 of The Spec gives that comparison at each push to Dispatch.
The guard reads every file under .github/workflows, .github/actions, .github/scripts and scripts
as text, names each place where the command's name and then the word compare follow each other, a
comment or a quoted text too, and fails on it. It does not find a command that an expansion, an
escape or an alias builds, or one with another word between the two. It fails when it read no
workflow.
