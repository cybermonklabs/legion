# Notes for the cache fills

The derivations and the history behind `.github/workflows/ci-caches.yaml`,
the workflow that fills the Actions caches ci.yaml's jobs restore. A `# why:` line of that file
that names this file names the section here that
holds the derivation or the record its text rests on.
A derivation or a history of ci-caches.yaml comes here, and the workflow keeps a line or two beside
the value or the step it is about, with a `# why:` line that names the section. Its longer comment
blocks moved here when it neared the 64,000 bytes .github/scripts/check-workflow-files.sh holds each
workflow file to.

## Why a workflow of its own fills the caches, on a push to main

ci-caches.yaml fills the Actions caches ci.yaml's jobs restore, so a pull request or a merge group
finds them warm. ci.yaml runs on no push to main: the queue tests every change on the tree it
lands as, so a run on a push to main would only test that tree again.
No step of that workflow saves a cache entry any more, and the actions it calls save only in a
dispatched or a scheduled run, so the caches it restores need a filler of their own, and
ci-caches.yaml is it.

Why the filler runs on a push: a run reads the cache scope of its own branch and that of the default
branch, and only an event that writes the default branch's scope - a push to main among them -
leaves an entry every later run can read.
A merge-group save reaches no later run; a pull request's save can be restored by that same pull request's later runs, but not by main or another pull request.

A leg of a matrix that fails leaves the other running (`fail-fast: false`, in every matrix of the
workflow): a cancelled leg saves nothing, and one architecture's fill has no reason to cost the
other's.

ci-caches.yaml does not fill go-docs: docs-pages.yaml saves it on this same push, from the build job
it shares with ci.yaml's docs job. Nor the Bun cache: .github/actions/setup-bun reads and writes it
on main, and the workflows that run there call it, ci-caches.yaml's dispatch-builds job too. The
entries it fills that are no Go family are in
.github/ci-notes/ci-caches.md#the-entries-that-are-no-go-family.

## When the workflow runs, and why it has no paths

A push to main is what writes the default branch's cache scope; workflow_dispatch fills a family by
hand, after a Go bump, a move of the Lean toolchain or an eviction. No `paths:`: the families filled
on every push hold the build of many packages of a module and of the modules it imports, so nearly
any change to Go code is theirs, and a push that changes none of it compiles nothing on the restored
entry; the other keys hold a Go version, that toolchain file's hash, a Dispatch release's commit
or, for go-envoy-infra, the hash of the infra workspace's module files, not a file list,
so what the push touched decides nothing for them.

A release is tagged minutes after its push to main, after release-envoy-listener.yaml builds.
The push's own fill resolves the preceding release.
Pull requests and merge groups after the tag ask dispatch-two-builds for the new one.
That workflow's release_publish job dispatches ci-caches.yaml on main with `only: dispatch-builds`.
The dispatch runs the Dispatch build jobs and the prepush-strace lookup; every other job's `if:` leaves that run out, since a release changes none of their keys.
A release changes no prepush-strace key either: that job shares the Dispatch build jobs' condition, so the run spends one exact-key lookup on it and builds only when main's entry is gone.

A dispatch with `only: bazel` runs the Bazel fill alone: the bazel-units, bazel-repository and bazel-superseded jobs, which save only the Bazel repository cache and its repo contents cache.
It fills that cache on a branch other than main before a measured run of ci.yaml on that branch, such as a run that times the jobs Bazel selects on a scratch branch.
Such a run must restore the go-* and elan entries from main, as a merge group does, so this fill saves none of them on the branch; saved there, they would also add their gigabytes to the repository's cache total, past which GitHub evicts main's entries.
A push counts as `all`.
Each job that runs on `all` alone carries `if: (inputs.only || 'all') == 'all'`, which a push's empty input meets.
The Bazel jobs carry `inputs.only != 'dispatch-builds'`.
The Dispatch build and prepush-strace jobs carry `inputs.only != 'bazel'` beside `github.ref == 'refs/heads/main'`.
envoy-infra-superseded calls no status function and needs envoy-infra, so it is skipped with it.

## One fill at a time per ref, and no cancellation

One fill at a time per ref, and no cancellation: a cancelled run saves nothing, so cutting the running fill short would leave the caches where the fill before it left them, and the next fill would compile both commits' changes.
One at a time also keeps a superseded job's deletes from meeting another fill's save.
The default queue holds the newer run until this one ends, and a push after it replaces the one waiting, since the newer commit's fill holds what the waiting one's would.
A dispatch-builds run has a group of its own, so it never replaces a waiting push fill, whose Go families it would not fill; it can run beside a push fill, and dispatch-builds-superseded deletes no main entry newer than the one it keeps, so neither run's deletes take the other's new entry.
A bazel run has a group of its own for the same reason.
It fills another branch, where no push fill runs; beside a push fill on main, bazel-superseded too deletes only the entries created before the one it keeps.

## Why the superseded jobs alone may delete entries

Reading the tree and the caches is all ci-caches.yaml does except in its five cleanup jobs.
The cache scope needs no token scope of its own, and nothing in it reports a check or writes an artifact.
Only `refill-superseded`, `envoy-infra-superseded`, `dispatch-builds-superseded`, `prepush-strace-superseded` and `bazel-superseded` take `actions: write`, to delete entries a fill replaced or this repository keeps no more, and build nothing.

## The Go families, their readers and their runners

Eight Go families, each one a restore step of ci.yaml's run names, keyed on the runner's
architecture and on the Go version the family's own module installs (go-envoy-infra on the hash
of its module files too, for the reason its job gives): go-notices (lint's notices step),
go-daemon (typecheck, text-checks, daemon-go, step-models-chain and pi-legion), go-envoy
(envoy-go-build and its readme-guard job, envoy-e2e-local, envoy-session-stall
and envoy-refill, the embedder and ask-card jobs of .github/workflows/dispatch-browser.yaml,
the re-record job of .github/workflows/dispatch-browser-nightly.yaml, and ci-caches.yaml's
envoy, envoy-darwin-vet and envoy-linux-vet jobs), go-envoy-test
(envoy-go, the multiprocess and
visual jobs of .github/workflows/dispatch-browser.yaml, which run on its full lane alone, the
lane ci.yaml's dispatch-browser job and dispatch-browser-nightly.yaml call it with: those two
build the Dispatch server with cgo on, whose packages
the go-envoy entry's build of the listener, natsd and fixturebuckets alone does not hold, the two jobs of
.github/workflows/ci-job-dispatch-two-builds.yaml, whose ceiling step and twobuild test step build
out of that same set, the dispatch-memory job of .github/workflows/ci-job-dispatch-memory.yaml
(not its dispatch-memory-cistore, which restores no Go family),
dispatch-multiprocess, whose ceiling step and tests read its modules and objects, and pi-legion,
after its go-daemon restore, for its suite's Dispatch server, listener and connections builds,
.github/ci-notes/ci-job-pi-legion.md#why-pi-legion-restores-go-envoy-test-after-go-daemon),
go-envoy-smoke
(envoy-smoke, whose three go commands build in the root workspace: the smoke test, and
envoy-infra's host live tests and plugin; .github/ci-notes/ci-caches.md#the-envoy-smoke-family),
go-envoy-race (every leg of
envoy-go-race, envoy-go-race-api and envoy-go-race-docs, the envoy race lane),
go-envoy-darwin-vet (envoy-go-build's darwin vet, whose build cache is a directory of its own,
the GOCACHE of that step's env) and go-envoy-infra (envoy-infra-build and envoy-infra-go, and the
build job of release-envoy-infra.yaml).

A job restores a family only where its own host go reads one: a run step's go build, run, test or vet, or a Bazel test that runs the host go outside the sandbox (setup-bazel's `export-go-env`), such as a daemon test's host-built `legion` command or a go vet target.
Bazel compiles a job's own Go tests with its own Go SDK and reads no family.
Two jobs restore none.
plugin-pack's tests run
Oh My Pi, `bun pm pack` and tar; its host go runs `go env` and bazel-test's
`go tool test2json`, which reads no module and builds the standard library's cmd/test2json into
an empty build cache in each run, so the job pays for that build rather than for a restore of
the whole go-daemon entry. envoy-go-checks' unit holds no go_test, and its harnesses that name
go put a stand-in go on PATH, so its host go runs `go env` and nothing else.

The key carries `runner.arch` because Go's build cache holds the objects of the architecture that
compiled them: an entry an x86_64 runner filled gives an arm64 job its modules and none of its
objects. So each family is filled on every architecture one of its readers runs on, one matrix
leg per runner: go-notices and go-envoy-race on ubuntu-24.04-arm alone, where lint and the race
lane run; go-daemon, go-envoy, go-envoy-test and go-envoy-infra on ubuntu-24.04-arm and on
ubuntu-24.04 both, since each has a reader on each (typecheck, text-checks and the envoy lanes but one on the
first; daemon-go, step-models-chain, pi-legion, envoy-go-build,
the browser lane, the two-build jobs and the release builds on the second);
and go-envoy-smoke and go-envoy-darwin-vet on ubuntu-24.04 alone, where envoy-smoke and
envoy-go-build run. A leg builds what that
runner's readers build and no more: go-daemon's arm64 readers are typecheck and text-checks, whose
host-go tests load the daemon module against the export data typecheck's vet compiles, so its arm64 leg
runs typecheck's vet and leaves the test and race builds to the x86_64 leg; go-envoy-test's
x86_64 leg leaves both agent-secrets' builds
(#why-the-go-envoy-test-fill-builds-agent-secrets) and the API's counted test binary
(#why-the-go-envoy-test-fill-builds-the-apis-counted-test-binary) to the arm64 leg, where
their envoy-go readers run.

go-notices carries the architecture before the OS (go-notices-<arch>-<os>-go<version>) and the
other seven after it: the go-notices entry holds go-licenses, a program lint's notices step runs,
and a run of a workflow file older than the architecture in the key restores by go-notices-<os>-,
which an <os>-<arch> key starts with (ci-job-lint.yaml's restore step says what that did). One Go
setup per leg, since the key carries the version that module's go.mod names: the daemon's go.mod
for go-daemon and for go-notices, which lint installs the daemon's Go for; the envoy module's for
go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race and go-envoy-darwin-vet (go-envoy-smoke
builds in the infra module's workspace too, on that same Go, as envoy-smoke does); the infra
module's for go-envoy-infra.

A fill's restore asks for the readers' key, with that key and a `-` as its restore-keys. GitHub
matches the key itself as a prefix too, so an entry of another Go version is restored only when
that version's text starts with this one's (go1.27.30 for go1.27.3), and Go keys every object of
its build cache on the toolchain that compiled it, so such an entry costs only its download. No
entry carries the readers' key itself, so GitHub's matching gives a reader the newest entry whose
key starts with it: the last fill's.

## Why each fill builds on the newest entry of its family

Every Go family but go-envoy-infra is filled again on every push to main: the fill restores the
newest entry of its family, runs on it the build its readers run, and saves the result under the
readers' key followed by the commit (`-${{ github.sha }}`), so a reader's prefix match finds the
last fill's entry.

These keys used to name the Go version alone, and the fill saved only when that exact key was
missing, so each family was filled once per Go version. The go-daemon, go-envoy and go-envoy-test
entries every job restored on 2026-11-22 had been saved on 2026-11-18 between 13:03 and 13:08Z
(go-notices' on 2026-11-19), and at main's e7381b7d4c9 a job that restored them had to compile
again 312 of the daemon module's 335 packages and 573 of the envoy module's 618 (`go list -test
-deps -f {{.Stale}}`); from an entry filled five merges earlier, 135 and 321. The
refill-superseded job deletes every other entry of the family once the new one is listed, so each
family keeps one entry per runner, as it did before. A job that is downloading a deleted entry at
that moment gets a cache miss: actions/cache/restore warns and the job goes on, compiling what the
entry would have given it, so it is slower, not failed.

## Why each fill keeps only what its own build used

Each fill keeps in the build cache only what its own build used: a step before the build marks
every restored entry unused, the build marks what it reads or writes, and a step after it deletes
the rest (.github/scripts/go-cache-working-set.sh). Without that, an entry grew with each fill: a
build adds the objects of every package that changed and nothing takes the replaced ones out, since
Go's own trim deletes only what no build has used for five days and every fill was within that.
go-envoy-test grew from 690 MB on 2026-11-22 to 2,039 MB by 19:18Z on 2026-11-23, and its restore from 15.5 s to 59 s at the median, measured in a dispatch-browser job that restored it before it built the suite's Go binaries.
The module cache keeps every extracted module version it has downloaded, with its adjacent metadata.
`end` deletes unused build objects and module zips, not old extracted versions or their `.info`, `.mod` and `.ziphash` files.
Those versions can accumulate across fills.
A Go bump starts the family again: after a bump the fill finds no entry of the
new Go (unless an older version's text starts with the new one's, as the section on the Go families
says) and builds from nothing.

## What the go-daemon fill builds on each leg

go-daemon keys on packages/daemon/go.mod's Go: ci.yaml's typecheck, daemon-go,
step-models-chain and pi-legion set Go up from it. One leg per runner, because typecheck runs on
ubuntu-24.04-arm and the other three on ubuntu-24.04, and the key carries the runner's
architecture. Each leg builds what its runner's readers build: typecheck's vet on both, and the
test and race builds on the x86_64 leg alone, since no job that reads the arm64 entry runs them.
Each push fills it again from its newest
entry (.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family).

What typecheck builds is the vet behind the e2e tag. It is the one build of this family an arm64 job
makes (.github/workflows/ci-job-typecheck.yaml), so both legs run it. typecheck's darwin vet is the
one build left out: its darwin objects, about 1.65 GB of build cache on a devbox, would ride in an
entry every job that restores go-daemon downloads, and the step builds them in about two minutes
(run 43990864191).

The fill's x86_64 leg builds the test binary of every package (`go test -c -o /dev/null ./...`)
and the race build of five packages, whose objects are cache entries of their own. Those five are
four packages of the `daemon-go/race` unit (internal/intake, internal/launcher,
internal/sessionproxy and internal/shimwire) and the package of the
`daemon-go/race-daemon` unit (internal/daemon).
The first unit's other targets (admit's operation tests, internal/rolefile and internal/testbuild) and the second's (cmd/legion) are not in it.
Those units are Bazel runs under `--config=race`,
whose objects Bazel's own caches hold, so the race build's one host-go reader is daemon-go's
forced-order targets (`forced_order_daemon_test` and `forced_order_daemon_v2_15_3_test`, in its
`legs` unit): forced-order.sh runs `go test -tags odatrace -race ./internal/testnats/` in the
daemon module, in a copy of go.work with absolute `use` paths and nats-server replaced by a hooked
copy in a new temporary directory. Go keys a compile on the package's directory
(cmd/go/internal/work/exec.go, `dir %s`), so nats-server's packages and the packages that import
one cannot share an entry with a build of the checkout: they compile in each run, whatever the
fill built (and in the checkout internal/testnats/hooks.go does not compile under `-tags
odatrace` at all, since it calls the hooks the patch adds). Of the 58 packages outside the
standard library that `go list -race -tags odatrace -deps -test ./internal/testnats/` names, test
variant and test main included, 37 neither belong to nats-server nor import it: they and the race
standard library, with their vet facts, are what the reader takes from this fill, and all of them
are in the five packages' race build (`go list -race -deps -test` of both). That
race build compiles 1,474 packages outside the standard library, so most of it is read by no host
go. The test binaries are compiled and never run (`go test -c -o /dev/null` links each one and
writes nothing): running them would want tmux, jj, Oh My Pi, uv, container images and a Postgres
service, and the build cache this entry holds is what a compile leaves. The x86_64 leg alone:
daemon-go, step-models-chain and pi-legion run on ubuntu-24.04; their tests are
Bazel runs, and the host go they run (the Bazel tests that call it through setup-bazel's
`export-go-env`, and Stage 1's `go build ./cmd/legion`) reads these objects.

Why the race build stays this broad. A fill of only what the reader shares, `go build -race -tags
odatrace -o /dev/null` of the 268 packages (231 of the standard library and 37 outside it) that
list names, less nats-server's and its importers, was run in a 2-CPU pod from an empty cache as a
trial, and is not what the fill runs: it took 40 s and left 147 MiB of build cache. `go build`
writes no vet facts, which a `go test` leaves for the packages it compiles and their dependencies.
The reader's run on that cache (`go test -list` of ./internal/testnats/, as forced-order.sh builds
it) found 267 build actions cached and ran 20 (nats-server's 16 packages, and the four above
them: the envoy module's internal/testnats, testnatsinprocess, the daemon's internal/testnats and
its test main), then ran 277 vet actions, 258 of them on packages the trial had compiled, 9.1 s
of command CPU. Not measured: the same run on a cache the fill left, whose vet facts this text
reads from go's build and from one run (after a `go test -c` in the checkout that compiled these
dependencies and failed at internal/testnats itself, 259 of the next run's 278 vet actions were
cached), and the download the smaller entry would save on a runner. A change to what an entry
holds waits for a measurement on a runner, so the fill stays the five packages' race build. For
the `v2.15.3` target, which raises four modules to the releases nats-server v2.15.3's go.mod
requires, 11 of the 37 packages (those in or importing the raised modules) compile again in that
run whichever fill.

## What the go-notices fill builds

go-notices is filled in a job of its own on ubuntu-24.04-arm, the runner of lint, whose notices step
the family belongs to. It keys on packages/daemon/go.mod's Go, which lint installs, though that step
also builds the envoy and infra modules' commands, and on the runner's architecture before the OS,
as lint's restore does: the entry holds the go-licenses that step runs, and an `<os>-<arch>` key
would start with the `go-notices-<os>-` prefix of a run of a workflow file older than the
architecture in the key, which then restores this arm64 program on x86_64.

The job runs the very script lint's notices step runs, .github/scripts/go-release-notices.sh: the
same loops over .github/go-release-targets.json, .github/agent-secrets-client-targets.json and
.github/envoy-infra-targets.json, with the same GOOS, GOARCH and CGO_ENABLED per target, so the
modules it downloads, the go-licenses it builds under ~/.cache/legion and the objects it leaves are
the ones lint restores. go-licenses sits there in a directory that names this runner's OS and CPU
(scripts/go-third-party-notices.sh), so a lint on another CPU that restores this entry finds no
go-licenses at its own path and builds one rather than run this one. One script and not a copy of
those loops, because a copy stops warming a target the day lint gains one, and nothing fails: lint
just builds those objects cold on every run.

## What the go-envoy fill builds, and why it runs no vet

go-envoy keys on packages/envoy/go.mod's Go, the module every job that restores it sets Go up from.
Each push fills it again from its newest entry
(.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family). One leg per
runner: the envoy lanes that restore it run on ubuntu-24.04-arm, and envoy-go-build,
the browser lane's embedder and ask-card, the nightly browser re-record and ci-caches.yaml's
darwin and linux vets restore it on ubuntu-24.04.

The envoy job builds the three binaries envoy-e2e-local's scripts/e2e-local.sh and
envoy-session-stall's test/envoy-stack.ts build: the listener, the in-process NATS server's natsd
and fixturebuckets, which provisions that server with the buckets a listener copies. An -o ending
in a separator names a directory, as
envoy-stack.ts's build does, so the three main packages build in one command.

On x64, envoy-go-build also reads this family for its paired architecture-check and spec-check build (.github/ci-notes/ci-job-envoy-go-build.md#one-build-for-the-paired-dispatch-checks).
The fill builds those two commands through `.github/scripts/build-envoy-command.sh` inside the working-set window, so `end` keeps what they use.
That helper builds with `GOWORK=off`: the module versions the commands build with can differ from the workspace's, so the listener, natsd and fixturebuckets workspace build does not warm them.
The build populates Go's cache normally; the entry contains no checker verdict or separately saved binary.
Only x64 warms this pair because its consumer runs on ubuntu-24.04.

On x64 only, the fill also lists the dependencies of every darwin tagged-test set, which extracts the module sources the listener, natsd and fixturebuckets closure does not reach.
The darwin vet's readers restore this entry for their module cache, and the vet downloads each tagged-test module source the entry lacks.
The step runs `go_build_tags.py . darwin arm64` and lists dependencies with `GOOS=darwin GOARCH=arm64 go list -deps -test "$flag" ./...`.
The loop uses every generator selection, including empty and negated-tag selections.
ARM64 keeps its listener, natsd and fixturebuckets work, since no reader of the darwin vet runs there.
The step sets `GOCACHE` to `${{ runner.temp }}/go-build-hydration`, a build cache of its own outside the saved `~/go/pkg/mod` and `~/.cache/go-build`.
`go list -test` writes each listed package's generated test main to the build cache (cmd/go/internal/list/list.go), and the go command writes an index of each module directory it reads there (cmd/go/internal/modindex/read.go).
In the default build cache those entries would be saved with the entry, and every x64 reader would restore them; the darwin vet reads its own build cache, not them.
The module sources still go to `~/go/pkg/mod`, since `GOMODCACHE` defaults to `$GOPATH/pkg/mod` whatever `GOCACHE` is (cmd/go/internal/cfg/cfg.go).

envoy-go-build's darwin vet is left out: its darwin objects, about 1.7 GB of build cache on a
devbox, would ride in an entry every job that restores go-envoy downloads. They have a family of
their own, go-envoy-darwin-vet, which the envoy-darwin-vet job fills.

The darwin vet's readers get their module sources from this one restore.
A second module restore after the go-envoy one would unpack over extracted read-only trees, and a restore comes before every step that can write the path it names.
Every x64 reader listed above restores the larger entry, even without a darwin vet. Its added archive bytes and restore time are not measured on a runner.

To check that an entry holds the closure, set `HOME` to an empty private directory.
The restore extracts an entry with `tar -xf <entry> -P -C $GITHUB_WORKSPACE`, and on a GitHub-hosted runner that directory is `/home/runner/work/legion/legion`, three levels below the runner's home.
So extract only the saved x64 go-envoy entry with the same `tar`, from a directory three levels below that `HOME`, such as `$HOME/work/legion/legion`: its module tree then lands at `$HOME/go/pkg/mod`, which is `GOMODCACHE`.
Run in `packages/envoy` of the checkout of the commit that ends the entry's key, with the entry's Go on `PATH`, `GOTOOLCHAIN=local`, `GOCACHE` set as the vet step sets it, and no other Go variable:

```bash
flags=$(GOPROXY=off python3 ../../.github/scripts/go_build_tags.py . darwin arm64)
while IFS= read -r flag; do
  GOOS=darwin GOARCH=arm64 GOPROXY=off go list -deps -test "$flag" ./... >/dev/null
done <<< "$flags"
```

Run it as `bash -e <file>`: a loop's status is its last iteration's, so a failure in an earlier tag set would otherwise be lost.
`GOPROXY=off` forbids every download, so a module the entry lacks makes `go list` fail naming it.
This is a source-closure check, not a vet or a test.

The fill runs no go vet, on purpose (PR #5289): with one, full or -stdmethods alike, the saved x64
entry was 475 MB against 202 MB without, so a go-envoy reader that vets reruns cgo for net, os/user
and runtime/cgo, and that is the chosen cost.

The envoy job's time limit. Warm, on its newest entry, the listener and natsd build alone: 37 s a
leg (jobs 138290290861, 138290290676). Cold, from an empty module and build cache, the same build:
61 s and 48 s, the build 37 s and 25 s, before a save of about 0.5 GB (probe run 45375660275, jobs
138381154486 and 138381153841). The x64 leg with the listing has no measured hosted time. A builds
Job, infra8482-k4-cache-proof-rskhn, estimated it cold at 167.4 s against the 10-minute limit:
135.4 s measured, plus 32 s for the hosted setup and save.

## Why go-envoy-test is filled in a job of its own

go-envoy-test is filled on go-envoy's Go and runners, in a job of its own, so its restore comes
before every build that writes what it restores: it restores its newest entry, then builds the
listener, natsd and fixturebuckets as the envoy job does and starts the test binary of every
package, and saves. Its entry holds go-envoy's objects too, built in that job on its own entry:
envoy-go's tests build the listener and natsd, and the browser lane's jobs that restore this family
build commands of the same module. In one job with the envoy fill, this restore unpacked over that
fill's build and needed the module cache made writable first.

## The envoy race lane's family

go-envoy-race holds the race build of every package of the envoy race jobs (`envoy-go-race`,
`envoy-go-race-api` and `envoy-go-race-docs`), the modules they need, and the plain build of the
connection sizing program the Postgres-backed legs' pg-connection-ceiling.sh steps run
(`go run ./internal/dispatch/store/cmd/connections`). The envoy-race job fills it on
ubuntu-24.04-arm, the runner of all three jobs, on every push to main, as the other families are
filled; every leg of the three jobs restores it.

`envoy-go-race-docs` keeps its native `go test -race` run and reads this entry's race objects and modules.
The other race lanes use Bazel under `--config=race`, whose objects Bazel's caches hold.
Each Postgres-backed leg's native sizing step also reads the sizing program's objects and modules.
The `forced-order` unit of `envoy-go-race`
(`forced_order_test`, `forced_order_linked_test`, `forced_order_v2_15_3_test` and
`forced_order_v2_10_29_test`) reads the race standard library, reusable objects from the fill's
race build, and their vet facts: forced-order.sh runs `go test -tags odatrace -race` on
`./internal/testnats/hooktest/`, `./internal/testnats/hooktest/skiponly/` (in `forced_order_test`),
`./internal/bus/`, `./consumernames/`, `./cmd/listener/` and `./internal/dispatch/legion/`, against a hooked copy of nats-server in a new temporary directory.
That `go test` is the one host-go race reader of this family, as it is of go-daemon's race build
(#what-the-go-daemon-fill-builds-on-each-leg). Go keys a compile on the package's directory
(cmd/go/internal/work/exec.go, `dir %s`), so nats-server's packages and the packages that import
one cannot share an entry with a build of the checkout: they compile in each run, whatever the
fill built.

The entry's size. The race build of the whole lane leaves 1.52 GB of build cache and 1.03 GB of
module cache on disk, 327 MB and, without the module zips the fill deletes, 129 MB compressed
(probe run 45779631560, job 139771656168): about 0.46 GB saved, one entry, kept alone by
refill-superseded.
The repository held 18.6 GB in 369 entries on 2026-11-26 at 08:20Z, above the 10 GB GitHub's
default allows, and the limit set for it is not readable with a workflow's token
(actions/cache/storage-limit answers 403). Over its limit GitHub evicts the least recently used
entries first; on that day those were BuildKit blobs last read on 2026-11-25 at 21:10Z, not an
entry of a Go family, each of which is read on every run that restores it.

Why it is safe to restore an older entry. Go keys every object of its build cache on its inputs:
the source of the package and of everything it imports, the flags, the toolchain. An entry filled
on an older commit gives a reader the objects of every package that did not change since and
nothing else; a package that changed, or that imports one that did, compiles again, and the test
binary links from what is current. So a reader never links an object of another closure, whatever
entry it restored, and the per-push refill and refill-superseded keep the entry the last fill's:
what was wrong with the entries of 2026-11-18 was that nothing refilled them, not that they could
be read. After a Go version change the fill finds no entry of the new Go (its restore-keys carry
the version) and compiles everything; the readers' restore-keys carry no version, so they restore
the old Go's entry, whose modules they use and whose objects the new toolchain does not, and they
compile everything too, as every run did before this family.

The four targets of `envoy-go-race`'s `forced-order` unit compile a hooked copy of nats-server under `-tags odatrace -race`.
This entry gives them the race standard library, modules, and reusable objects and vet facts for unchanged dependencies shared with the fill.
The linked target also compiles `./internal/dispatch/legion/`, and the linked and v2.15.3 targets compile `./internal/bus/` and `./consumernames/`; their full closure is not covered by the hooktest and cmd/listener measurement below.
For hooktest and cmd/listener, `go list -race -tags odatrace -deps -test` found 638 shared packages outside the standard library, 899 with it, excluding test variants and packages belonging to or importing nats-server.
Those runs compiled the hooked copy and what imports it each time (22 build actions for the linked-server run).

Why the fill stays this broad. A fill of only those 899 packages, `go build -race -tags odatrace
-o /dev/null`, was run in a 2-CPU pod from an empty cache as a trial, and is not what the fill
runs: it took 166 s and left 736 MiB of build cache, where the fill's own `go list -race -deps
-test` names 1,155 packages (16 test binaries among them). `go build` writes no vet facts, which
a `go test` leaves for the packages it compiles and their dependencies. The linked-server run of
forced-order.sh on that cache (`go test -list` of hooktest and cmd/listener, as the script
builds them) found 898 build actions cached and ran 22, then ran 916 vet actions, 896 of them on
packages the trial had compiled, 39.1 s of command CPU; the daemon module's run (see
#what-the-go-daemon-fill-builds-on-each-leg) ran 258 such vet actions, 9.1 s. Not measured: the
same runs on a cache the fill left, whose vet facts this text reads from go's build and from one
run in the daemon module (after a `go test -c` that compiled these dependencies, 259 of 278 vet
actions were cached), and the download the smaller entry would save on a runner. A change to what
an entry holds waits for a measurement on a runner, so the fill stays the lane's race build. For
the `v2.15.3` target, 35 of the 638 packages (those in or importing the four modules v2.15.3
raises) compile again in that run whichever fill.

## The envoy-smoke family

go-envoy-smoke holds what ci.yaml's envoy-smoke compiles with the host go, and no more: the static
systemroots probe (`CGO_ENABLED=0 go build -buildvcs=false ./internal/smoke/systemroots`, as
`rdsbundle_test.go` builds it through `cmdtest`) and envoy-infra's provider plugin
(`go build ./cmd/pulumi-resource-envoy-infra`, built by `pulumitest.Plugin` and the schema check
step), built in the root `go.work` workspace. `smoke_test` and `host_test` themselves are Bazel
`go_test` targets, which the Bazel remote cache holds.

Why a family of its own. No other family holds the build of these three packages. go-notices
builds envoy-infra's commands too (ci-caches.yaml's notices job runs
`.github/scripts/go-release-notices.sh`, which cross-builds every envoy-infra command for each of
its release targets), but what it holds is the release commands' objects, not these. What
decides it is the measurement. go-envoy-test restored in
14 to 22 s and took the smoke step's compile to 1 s, but left the live step's at 174 and 228 s: when
that was measured, before packages/envoy/go.mod took golang.org/x/sys v0.50.0, the infra workspace
chose other versions of the modules the two share (golang.org/x/sys 0.49 there, 0.50 in the root
workspace), and it holds the Pulumi SDKs, which no envoy job builds. go-envoy-infra's
x86_64 entry holds the infra build, and took the live compile to 12 s, but restored in 32 to 56 s:
its 1,114 MB unpack to 1,565 MB of modules and 6,938 MB of build cache, since its fill also builds
the darwin vets and every package's test binary (ci-caches.yaml's envoy-infra job), and this job reads
about 3 GB of it. The restore's time is the unpacking: 42 of its 49 s in job 140490649374, the
download 7. Two
restores into one module cache do not both land.
The job's own entry, built from nothing with its three go commands, is 592 MB: 1,095 MB of modules
and 3,088 MB of build cache.

Measured on CI's runner, ubuntu-24.04, in scratch runs 45994580307 and 45998597537 (branch
probe/envoy-smoke-time, never merged). Each job ran envoy-smoke's own steps with one restore step
or none, and its time below leaves out the probe's own steps:

| restored | jobs | job, s | restore, s | live step, s (compile) | smoke step, s (compile) |
| --- | --- | --- | --- | --- | --- |
| nothing | 6 | 681.5 | - | 324.2 (191.6) | 112.8 (35.5) |
| go-envoy-test | 2 | 681.5 | 18.0 | 333.0 (200.8) | 76.5 (0.9) |
| go-envoy-infra | 6 | 522.7 | 49.3 | 138.2 (12.1) | 90.2 (13.7) |
| the job's own entry | 3 | 479.0 | 24.3 | 132.3 (6.0) | 76.7 (0.8) |

Run 45998597537 ran the first, third and fourth at once: 702.3, 526.3 and 479.0 s. Before the go
steps, `go list -deps -test -f '{{.Stale}}'` read 480 of the smoke test's 482 packages, 1,004 of
the live test's 1,005 and 947 of the plugin's 948 stale with nothing restored, and 1 of each on the
job's own entry. The tests themselves took the same time in every row (the live package 126 to
132 s, the smoke package 76 to 78 s), and all 17 jobs passed the same 8 smoke and 58 live tests
and subtests, none failed or skipped: the entry removes compile, not test. What the job has left
is mostly waits: once compiled, the live package ran at 19 to 25% of the VM's CPU.

The fill is go-envoy-test's: it restores the newest entry, marks it unused, builds and starts the
two test binaries as the job's go test does (`-run '^$'`, so no image or Docker is needed) and
builds the plugin, deletes what those builds did not use and the module zips, and saves under the
readers' key and the commit; refill-superseded deletes the entry it replaced. It runs on
ubuntu-24.04 alone, envoy-smoke's runner. Its key holds no module-file hash, as go-envoy-test's
holds none: the fill runs on every push, and Go's build cache is content-addressed. The scratch
fill built the two test binaries with `go test -c`, which leaves out the compile of each test main
(the section below): the one stale package of each test on that entry was its test main
(`internal/smoke.test` and `host.test`, `build ID mismatch`, read again with `go list -f
'{{.StaleReason}}'` on a cache built the same way), and the fill's `-run '^$'` start compiles it
too. The plugin's one stale package is the command itself, which no build installs. This host-Go
entry holds no test result for a job to report as cached: the fill's `-count=1` records none, and
native Go test readers also use `-count=1`.

## Why the go-envoy-test fill starts each test binary

The fill builds and starts each test binary of the envoy module with `go test -count=1 -run '^$' ./...`.
A `go test -c -o /dev/null ./...` would leave out one compile per package that a `go test` which runs the binary makes: the compile of the package's test main.
go test compiles the test main of a binary it runs and then deletes without DWARF, and the test main of a binary `-c` writes with it (cmd/go/internal/test/test.go of go1.27.3 sets the test main's OmitDebug to `!testC && !testNeedBinary()`), and the compile's action ID hashes that choice (cmd/go/internal/work/exec.go: `omitdebug %v`), so the two are different entries of the build cache.
`-run '^$'` builds and starts each binary as a `go test` that runs it does, to the last cached action, and runs no test, since `^$` matches none.
Every TestMain of the module opens a database, a NATS server or a build only when a test asks for one (testdb, testnats and cmdtest are lazy), except for storetest's and cmd/dispatch's.
Under Main or Run storetest finds or makes Open's template in TestMain.
Under MainEager or RunEager it also makes its Filled templates, and under MainEagerBuilt or RunEagerBuilt its Built templates.
`storetest` reads the variable that `DISPATCH_TEST_DATABASE_URL_FROM` names when that variable is nonempty, and `DISPATCH_TEST_DATABASE_URL` otherwise (`serverVariable`).
Template setup runs only where the selected variable is nonempty (the fill sets none) and never under `-test.list`.
A template it cannot make fails each test that asks for it, not the binary.
cmd/dispatch's TestMain also starts, before any test asks, the builds its selected tests are likely to need and the merge-group cancel's App keys (`startDispatchEarlyBuilds`, `early_builds_test.go`).
It starts them only where `DISPATCH_TEST_DATABASE_URL` is nonempty (the fill sets none), and never under `-test.list` or `-test.count=0` (`selectedTopLevel`).
So each binary starts and exits; the fill needs no Postgres or image, so a TestMain that always opened a database at its start would fail the fill and say so.
The fill makes no natslive build: envoy-go's natslive unit is a Bazel run under `--config=natslive`, whose test binaries Bazel's caches hold, and no reader's host go builds under that tag (cmdtest's builds in those tests pass none).
`-count=1` keeps the fill from saving test results, as every reader passes it too.

Who reads what.
The test suites of envoy-go, dispatch-memory, dispatch-multiprocess and dispatch-two-builds are Bazel runs, whose test binaries Bazel's own caches hold, so the host go of those jobs reads the fill's package objects: the `go build -buildvcs=false` of commands that cmdtest runs inside the tests, the `go run` of the sizing program, `go build ./cmd/dispatch`, the `go vet` targets, `go list -export`, and the commands dev-stack.sh builds.
Two jobs run a host `go test` of a package of the checkout that no overlay changes, and read that package's test binary: database-skips.test.sh, in envoy-go's `skips` unit on ubuntu-24.04-arm, which runs database-skips.sh (a plain `go test -json -count=1`) on `./internal/cipher/api/`, `./cmd/cipherd/`, `./internal/holdrecord/`, `./internal/dispatch/api/` and `./internal/fold/`, and the `go-checks` job of ci-results.yaml, on ubuntu-24.04, which runs `go test` on any package a `.dispatch/spec` check names (none is named today).
Three Bazel tests build a counted test binary with the host go (`go test -c -covermode=<mode> -coverpkg=...`): spec_form_terms_counted_test.go of internal/dispatch/api, and counted_work_test.go of internal/dispatch/specform and of internal/dispatch/pmdoc.
The packages they cover have cache keys of their own; the API fill now builds its counted binary as described below, while specform's and pmdoc's counted readers remain unmeasured.

Why the fill stays this broad.
A fill of only what the readers above are known to read, a `go build -buildvcs=false -o /dev/null` of the 1,364 packages with Go files that `go list -deps -test ./...` names, test variants and test mains left out (290 of the standard library, 1,043 outside it and 31 `main`), then `go test -count=1 -run '^$'` of the five packages database-skips.test.sh runs, was run in a 2-CPU pod from an empty cache as a trial, and is not what the fill runs: the build took 303 s and the five test binaries 147 s, and left 1,793 MiB of build cache, where the fill's own `go list -deps -test ./...` names 1,988 packages (375 test variants and 246 test mains among them).
The trial's total build time was 450 s.
What the trial leaves out is the compile of every other package's test variant and test main.
The download the smaller entry would save on a runner remains unmeasured.
That smaller plain-fill trial still waits for runner evidence before replacing the broad plain build.
So the fill stays one `go test` of every package.

## Why the go-envoy-test fill builds the API's counted test binary

The arm64 go-envoy-test fill also compiles the counted binary that spec_form_terms_counted_test.go builds.
It uses that test's `go test -c` command with `-vet=off`, `-covermode=atomic` and `-coverpkg=github.com/sjawhar/envoy/internal/dispatch/api,slices,sort,maps`.
The coverage build instruments those four packages, so their compiles and the compiles of their importers have different build-cache entries from the plain `go test` of every package.
No step of the fill built those entries, so its `end` step kept none of them in the saved entry.
The added step compiles the binary only, runs no test and needs no service.
The x64 leg does not run it.

The reader that showed the missing build was [envoy-go / envoy-go (race-impossible share)](https://github.com/cybermonklabs/legion/actions/runs/48830676926/job/150151595962), on ubuntu-24.04-arm with 4 CPUs, restoring go-envoy-test.
`//packages/envoy/internal/dispatch/api:api_norace_test` failed after 454.6 s.
Its first failure was "the build of the counted test binary: gave up at the shared wait's margin before the test binary's deadline".
The job's public `go-test-events-150151595962` artifact records 453.03 s for the API test process tree and 372.1 s user + 456.1 s system = 828.2 CPU-seconds in its children.
The job-wide change in build-cache entries was `new_cache_entries=6035`.

The CPU record does not split the API tests' own CPU from the counted build's; compilers still running when `go` is killed would be absent from it.
`new_cache_entries` is job-wide and names no command.
Attributing all 6,035 entries or all 828.2 CPU-seconds to the counted build is therefore an inference, not a measurement.

The composite step "Test what the race build cannot run at all or at full size" has a 12-minute timeout.
The API binary started about 274-276 s into it, after Bazel's analysis and compilation, leaving a nominal 444-446 s of the 720 s.
The public job log opens the composite group at 17:22:33.443092Z, prints the API's 454.6 s failure at 17:34:42.618232Z and records the timeout at 17:34:42.688027Z.
The inner action reports `duration_ms=727904`, about 727.9 s of actual wall time.
That overshoot is not extra configured allowance, and the timeout also cut retention.
The separate `docs_norace_test` timed out after 495.3 s and has no CPU record: a binary Bazel kills writes none.
The 4-CPU runner was saturated before and during the counted build.
The share of system time, 456.1 s system against 372.1 s user in the API tree, remains unexplained.
No common cause of the two failures is shown.

Warming cannot eliminate compilation of a changed API package under coverage, its test variant or its test main.
It cannot eliminate linking the binary or executing the counted runs.
This change claims neither target will pass and makes no timing or capacity promise.
The counted build runs under Bazel's test environment, which forwards GOCACHE, GOMODCACHE, GOPATH, GOPROXY and GOROOT through .bazelrc, but not GOFLAGS or GOTOOLCHAIN.
Whether the fill's action IDs match the reader's remains unmeasured until a reader restores the new entry.

Before the merge, the entry's growth and the added step's time are unmeasured.
The workflow runs only on a push to main or a dispatch ([When the workflow runs, and why it has no paths](#when-the-workflow-runs-and-why-it-has-no-paths)), so no pull-request run can measure this change.
A manual dispatch is not used for it.
For this additive API build, the first runner measurement is the first automatic fill on main after the merge.
Its `go-cache-working-set.sh end` line prints what it kept, deleted and found new before the unchanged `actions/cache/save` step publishes the entry.
Those totals describe the whole fill, not the counted command alone.
The added step's timing records its duration, not a benefit or an isolated cache measurement.
This is the measurement procedure for the additive API build, not a change to other fills' measurement rules; the save policy and every key are unchanged.
No such measurement exists yet.

The envoy-test timeout comment's warm 2.9 and 2.7 min per leg and cold 4.5 and 4.2 min before an 8 s save predate the arm64 counted build.
Its 30-minute timeout is unchanged.

## Why the go-envoy-test fill builds the parser's closure under -trimpath

The pi-legion suite's skill scenarios answer Dispatch's blocks through Dispatch's own parser, which they build with `go build -overlay … -trimpath` in packages/envoy (`packages/pi-legion/scripts/skill-scenarios/dispatch-blocks.ts#buildDispatchBlocks`): at module load of a dozen test files (`repositoryParser`, dispatch-fixtures.ts) and again at each served commit the cases name.
One build per commit and source digest is kept under a lock (`keptDispatchBlocks`), so one bun worker builds it while every other worker whose file loads it polls that lock every 250 ms.
`-trimpath` changes every action ID, the standard library's included, so neither go-daemon nor go-envoy-test, both filled without it, holds one object of that build, and each run compiled it from nothing: in the scheduled run of 2026-12-12 on main 72f8c297 (run 48952209070), approval-paths.test.ts spent 300.5 s and split-world.test.ts 299.2 s outside their rows, one compiling and one blocked on the lock.

The flag stays, because it is what lets those builds share a cache at all (dispatch-blocks.ts says so beside the flag): Go keys a package outside the module cache on its directory when `-trimpath` is off, and the suite's packages/envoy is never the directory a fill builds in.
The Bazel lane runs the suite in a copy at `$TEST_TMPDIR/ws` (bazel/bun/runner.sh), and each served commit is a checkout of its own, so without the flag the 127 envoy packages of the parser's closure would compile in each of them.
Nothing the suite runs reads the paths the flag strips.

So the x86_64 leg builds, under `-trimpath`, the five packages the parser's program imports from the envoy module (internal/dispatch/api, docs, model, pmdoc and routes) and with them their whole closure: 970 packages on main 747715948 with cgo on, as CI builds them, 242 of the standard library, 601 of other modules and 127 of the envoy module (`go list -deps` of the five).
The parser's overlay adds files to api, docs, pmdoc and routes, so those four and the packages of the closure above them compile again in the suite; the rest come from the entry.
The pi-legion job, on ubuntu-24.04, is the build's one reader once it restores go-envoy-test after go-daemon (cybermonklabs/legion#9243), so the arm64 leg builds none of it.
The step builds without `-overlay`: the overlay's files are the suite's (the glue forms its selector chooses), and they reach only the packages that compile again anyway.

Measured on 2026-12-12 in build pods of 4 CPUs, each on an empty `GOCACHE`, with the suite's own `repositoryParser()` run from a copy of the tree at another path, as the Bazel lane runs it.
From an empty cache the parser's build took 86.8 s, and after this step it took 17.7 to 28.4 s.
The same step without `-trimpath` saved nothing: the parser's build after it took 92.7 s.
The x86_64 entry grows by 118.7 MB compressed (+15.8%), and extracting it takes 1.6 to 1.9 s longer.
Not measured: the step's time on a warm leg, and the download's added time in each reader.

Beside `-trimpath`, the hit needs both jobs to use the same `GOMODCACHE`.
The cgo package `github.com/pganalyze/pg_query_go/v6/parser` names `-I<GOMODCACHE>/…/parser/include` in its `CFLAGS`, so its key, and with it the key of each package that imports it, carries that path even under `-trimpath`.
The fill builds with `~/go/pkg/mod`, and `.bazelrc`'s ci configuration passes the suite the `GOMODCACHE` that `go env` gives on the same runner, which is that path.

## Why the go-envoy-test fill builds agent-secrets

cmd/cipher's tests build agent-secrets through cmdtest.BuildCommand, which runs `go build
-buildvcs=false -o <binary> <flags> .` in the package's directory with the test's environment
(packages/envoy/internal/cmdtest/cmdtest.go, runBuild).
TestTheAgentSecretsBinaryBuildsWithoutThePrompt builds it for windows/amd64, freebsd/amd64 and
linux/386. TestABuildWithoutAStoreLinksNoneOfItsSDK builds it for linux with `CGO_ENABLED=0` and
the runner's own GOARCH, untagged and then once with each store's tag, `cipher_no_<id>`. No test
binary holds those objects. The first three are other targets. With `CGO_ENABLED=0`, net and
os/user build other files, so every package above them has other keys than in the cgo build of the
test binaries. A store's tag leaves that store's file out of the registry,
internal/cipher/secretstore/backends, so the registry compiles again, and so does the command,
whose action ID hashes its build info, which records the tags
(cmd/go/internal/work/exec.go of go1.27.3: `modinfo`). So the fill makes each of those builds,
in the same form. It reads each store's id off the `//go:build !cipher_no_<id>` line that
TestEachRegistryFileIsBehindItsStoresTag holds every registry file but backends.go to start with,
so a store added later gets its build with no edit of the workflow. `-o /dev/null` writes no binary
(cmd/go/internal/work/build.go drops a null output) and compiles what a named output does, since
no compile's action ID holds the output's path. Only the arm64 leg builds them: every job of
ci-job-envoy-go.yaml that restores go-envoy-test runs on ubuntu-24.04-arm, and no reader of the
x86_64 entry builds agent-secrets (#the-go-families-their-readers-and-their-runners).

Measured at main 3f98b94d7360, linux/amd64, in a 2-CPU pod, from an empty build cache: the
fill's untagged and three tagged linux builds took 74 s. After them, each of the test's four
builds, run as cmdtest runs it, compiled no package and linked once, where a tag the fill does not
build (`-tags=cipher_no_aws,cipher_no_gcp`) compiled two, the registry and main. In CI before the
fill made those builds, the test took 22.79 s of envoy-go leg 2, and its tagged subtests 1.87 s
(aws), 1.65 s (gcp) and 2.15 s (memory) (merge-group run 46515898707, job 142201218176): the
untagged build in the parent test compiled the closure, and each tagged build after it compiled
the registry and main again.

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
reads: the x64 go-envoy fill extracts the vet's tagged-test module sources into that cache. The job
runs on ubuntu-24.04 alone, the runner envoy-go-build runs on, and its key carries that runner's
architecture as every family's does. A job of its own, so neither this fill nor the
envoy jobs' can stop the other.

The vet runs cmd/vet through .github/scripts/go-vet-tool.sh, so the key go vet stores each
package's vet under holds no tag set (that script says why). Before, it held one: each of the
module's tag sets vetted every package again, and a change that added a tag to the module missed
every vet the entry held. INFRA-3928's pull request #6289 added two, and envoy-go-build ran past
its 15 minutes in jobs 148069399410 and 148082539175, this step 593 s and 586 s of them. Measured
at its head 4ef5ad36 on 4 CPUs of a devbox, on the entry main's fill had made: each of its 9 sets
vetted all 1,786 packages (285 of the standard library, 783 of the module's dependencies, 718 of
the module itself), 347 s and 1,229 CPU seconds; through go-vet-tool.sh the first set vetted them
and each later set only the 3 to 42 packages its tags build differently, 163 s and 433 CPU seconds.

## Why the fills delete the module zips

Go reads a module it has extracted from its tree, ~/go/pkg/mod/<module>@<version>. The zip that
tree came from, under ~/go/pkg/mod/cache/download/<module>/@v/, is read only to extract the tree
again when it is missing, and by `go mod download` and `go mod verify`: a build checks that the
tree and its .ziphash exist (cmd/go/internal/modfetch/fetch.go, DownloadDir), and the .info, .mod
and .ziphash files beside the zip stay. No job that restores these entries runs `go mod verify`.
One script ran `go mod download` on a module they hold: packages/envoy/scripts/forced-order.sh,
in daemon-go's leg 2, which restores go-daemon, and in envoy-go-race's two forced-order steps,
which restore go-envoy-race. The script took nats-server's tree from
`go mod download -json`, which fetches the zip whenever the cache holds none
(cmd/go/internal/modcmd/download.go calls DownloadZip), so on an entry without zips it would have
fetched that zip on every run. The script now reads the tree's directory from `go list -m -json`,
which fetches nothing, and keeps `go mod download` for a version no cache holds (its -server
2.15.3 and -server 2.10.29 runs). So every fill that saves a module cache deletes its
zips before the save: the end command of .github/scripts/go-cache-working-set.sh does it
for go-daemon, go-notices, go-envoy, go-envoy-test, go-envoy-smoke and go-envoy-race, and its
zips command alone for go-envoy-infra, which builds from nothing and
runs no begin. The go-envoy-darwin-vet fill runs end too, on the go-envoy entry it restores for its
module cache; its save holds only its own darwin build cache directory, so the zips it deletes
are in no entry and the delete changes nothing it saves. A job that does need a zip downloads it
again, as it downloads a module the entry never held.

go-envoy-test's were measured first, in its scratch runs above: 160 zips and 272 MB of the arm64
entry's module cache (150 and 210 MB on x64), stored as they are, since a zip does not compress
again. The saved entry went from 939 MB to 708 MB on arm64 and from 859 MB to 690 MB on x64,
though that fill also kept about 330 more build cache entries, and envoy-go's restore from 20 s to
16 s. On the entry without zips, `GOPROXY=off go list -deps -test ./...` passed, so every package
of the module and of its tests is served from the trees; with one tree removed from a copy of
that cache it failed, naming the module it had to download, and on the entry with zips the same
removal passed, since the zip extracted the tree again.

The other four families, measured in scratch run 45743937976: each fill ran as written here, and
for each family one job restored main's newest entry before any fill there saved (before) and
one restored the entry the fill saved (after), on the same runner type. Saved entries, in bytes:

| family | runner | zips deleted | before | after | restore, before / after |
|---|---|---|---|---|---|
| go-daemon | x64 | 202, 275 MB | 1,240,276,083 | 972,221,494 | 34 s / 15 s |
| go-daemon | arm64 | 202, 275 MB | 811,184,022 | 543,878,606 | |
| go-notices | arm64 | 306, 485 MB | 2,444,774,162 | 1,974,345,271 | 63 s / 61 s |
| go-envoy | x64 | 32, 65 MB | 185,401,062 | 122,633,397 | 3 s / 3 s |
| go-envoy | arm64 | 39, 77 MB | 201,671,639 | 129,748,341 | |
| go-envoy-infra | x64 | 202, 310 MB | 1,465,443,294 | 1,167,226,291 | 28 s / 26 s |
| go-envoy-infra | arm64 | 202, 310 MB | 1,892,710,447 | 1,594,620,716 | |

Each restore is one sample. go-notices' restore is mostly the extraction of its 12 GB build
cache, so its zips' 470 MB moved it little. On each entry without zips the fill's own set listed
with GOPROXY=off: `go list -deps -test ./...` with and without the e2e tag for go-daemon,
go-release-notices.sh itself for go-notices, `go list -deps` of the listener and natsd for
go-envoy, and `go list -deps -test ./...` plain, with pulumilive,natslive and for darwin/arm64 for
go-envoy-infra. That set, not `./...` of the module, since the go-envoy entry measured then held
only the listener's and natsd's modules. On a hardlinked copy of each entry with one of those modules' trees removed, the
same command failed, naming the module (jobs 139656698136, 139656780003, 139655579434 and
139659218601); on each entry with zips it passed, since the zip extracted the tree again.

The zips are not left out by a `!` line in the save's path list. actions/cache resolves its path
list with @actions/glob and `implicitDescendants: false`
(@actions/cache's internal/cacheUtils.ts, resolvePaths), so `~/go/pkg/mod` yields that one
directory, tar archives it whole, and a `!~/go/pkg/mod/cache/download/**/*.zip` line matches no
path the glob yields and excludes nothing: a save and restore of a module cache with that line
brought back both of its 2 zips (scratch run 45722872215, job 139585272669). It still changes the
entry's version, which hashes the path list (getCacheVersion), so every restore of the family
would have to carry the same line or miss.

## Why a lookup's save takes the lookup's key

go-envoy-infra, elan and the two Dispatch builds are looked up first (`lookup-only`, and no
`restore-keys`: the question is whether that exact key exists, and the answer downloads nothing),
and only a miss runs the build and saves what it left. Each of their keys carries a hash of the
files that choose what the entry holds, and a run that finds its key builds nothing. Each save takes
the key its lookup computed (`steps.<id>.outputs.cache-primary-key`), never a hashFiles() of its
own.

The build can change a hashed file (a go command may add the checksums it fetched to go.sum or
go.work.sum), so a hash taken after the build need not be the lookup's. go-envoy-infra's save
hashed its files again, and its key drifted: in run 45088325195 the lookup asked for
...-85ddfce1... and the save wrote ...-f2bbc22a..., so every push missed the lookup and built for
seven to ten minutes a leg.

## The entries that are no Go family

The entries ci-caches.yaml fills outside the Go families include the elan home the formal-models
job restores, keyed on the model's Lean toolchain pin, and the two earlier Dispatch builds
dispatch-two-builds restores, each keyed on a release commit and the build script's hash.
The prepush strace recorder (`prepush-strace`) is described in #the-prepush-strace-recorder.
The Bazel repository cache is described in #the-bazel-caches.
The `changes` job restores the shared Bazel repository cache and starts no remote cache: its setup-bazel call passes no cache input.

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: dispatch-browser.yaml's
shard and alone jobs run in the image this repository builds, which carries both, and
check-workflow-files.sh rule 14 refuses a save whose restore no job makes.

## What the refill-superseded job deletes, and why it is a job of its own

The entries of go-daemon, go-notices, go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race and
go-envoy-darwin-vet, and lint's two Bazel caches, that the fills replaced,
deleted once each fill has saved its new one. Each fill saves a new entry, over a
gigabyte for most families, so without this the entries would pile up: GitHub drops an entry only
after seven days unread, and over the repository's cache limit it evicts the least recently used
entries, which can be another family's live one. For each family and architecture this keeps one
entry of this ref, the one the fill just saved, and deletes every other one of that family, runner
and Go: those whose key is the readers' key followed by `-`, and the one under the readers' key
itself, which the fills saved before they named the commit and which would otherwise win every
reader's restore as an exact match. The family then holds what it held before this change, one
entry per runner, in a repository near its cache limit. A job that is downloading a deleted entry
at that moment gets a cache miss: actions/cache/restore warns and the job goes on, compiling what
the entry would have given it, slower but not failed. An entry of another runner or another Go is
no such entry and stays. None is deleted unless the new key is among this ref's entries, so a save
that did not land leaves the old entries in place.

A job of its own, so the token that may delete caches is in no job that builds code. Its legs, and
those of envoy-infra-superseded, dispatch-builds-superseded and codeql.yaml's gomod-superseded,
run .github/scripts/cache-superseded.sh, which took the
three step bodies out of ci-caches.yaml when that file came near its 64,000 bytes (a file at that
size moves its bodies to .github/scripts).
A cache key is text any build that saves on this ref chose, so the
script never splits or prints one raw: the list stays JSON, jq selects the numeric ids to delete,
and each id is checked to be a number before `gh cache delete` gets it. One leg per family and
architecture, each keeping the key that fill's leg saved, under the output name the fill gives it;
a leg whose fill saved nothing (it failed before its save) skips its steps, and the job runs when
any fill failed, so one failed fill does not stop the others' deletes. Every leg runs on
ubuntu-24.04-arm: gh and jq need nothing of an x64 machine.

## The go-envoy-infra fill, and the hash in its key

The infra module is bound in the root `go.work` beside `packages/daemon`, `packages/envoy` and
`tools`, and go-envoy-infra keys on `packages/envoy/infra/go.mod`'s Go and builds in a job of its
own, as ci.yaml's envoy-infra-build and envoy-infra-go do. Unlike the other families, its key also
carries the hash of the workspace and module files that choose the module versions it builds
(the workspace's `go.work` and `go.work.sum`, and the `go.mod` and `go.sum` of all four modules). An
entry keyed on the Go version alone would be refreshed only by a Go bump and go stale as those files
move, so the vets would compile again every module that moved under it. With the
hash, a push to main that changes those files misses the lookup and fills a fresh entry; a pull
request that changes none of them restores one built from the same module versions, and one that
changes them restores the newest entry by prefix and builds what moved. One leg per runner:
envoy-infra-build and envoy-infra-go run on ubuntu-24.04-arm, and release-envoy-infra.yaml's build,
which restores the family too, on ubuntu-24.04. envoy-infra-superseded deletes the entry each leg's
fill replaced.

The job's outputs name the key each leg looked up, and whether it filled it, under names of that
leg's architecture: a matrix job's outputs are combined from its legs, and an output both legs set
holds the value of whichever leg ended last. envoy-infra-superseded keeps each filled key, deletes
the entries it supersedes (this ref's go-envoy-infra entries of the same runner and Go with an older
module-file hash), and runs only after a fill.

What the envoy-infra job builds is what the host go of envoy-infra-build, envoy-infra-go and the
release build builds: the vet with both live-test tags, for linux and for darwin, on both legs, and
on ubuntu-24.04 the test binaries of release-envoy-infra.yaml's plain `go test ./...`, compiled and
not run. envoy-infra-build's race step ("Vet and race-test envoy-infra", `ci-job-envoy-infra-go.yaml`)
and envoy-infra-go's live step are Bazel runs, under `--config=race` and `--config=natslive`:
rules_go compiles their `go_test` targets into Bazel's own caches, not into the host go's build
cache this entry holds, and no host go of either job builds with -race or builds a natslive test.
So the fill makes neither build: of envoy-infra-build's steps only its two vet targets, which run
the host go, read the entry, and of envoy-infra-go's the host go builds its live tests make.
The darwin vet is in the fill because envoy-infra-build's `:go_vet_darwin` target runs it on the
host go, and built cold it takes minutes of that job's 32.

## What envoy-infra-superseded deletes

The envoy-infra-superseded job deletes the go-envoy-infra entries the envoy-infra fill superseded,
once that fill has saved the new one. A module-file change gives the family a new key, and the entry
under the old key, about 1.4 GB, is then read by no run of this ref: left alone it would hold its
space until GitHub drops it after seven days unread, and over the repository's cache limit GitHub
evicts the least recently used entries, which can be another family's live one. An entry the new one
supersedes is one of this ref whose key is the new key but for its 64-hex module-file hash: the same
family, runner and Go, with older module files, the hashless key of the fill before this one
included. An entry of another runner or another Go is no such entry and stays, so a fill that runs
once per architecture deletes nothing the other leg saved. None is deleted unless the new key is
among this ref's entries, so a save that did not land leaves the old entry in place. A job of its
own, so the token that may delete caches is in no job that builds code; cache-superseded.sh says how
it reads the keys. One leg per architecture of the fill, each keeping the key that architecture's
leg saved, under the output names the envoy-infra job gives it; a leg whose architecture filled
nothing skips its step. Both legs run on ubuntu-24.04-arm: gh and jq need nothing of an x64 machine.

## The two Dispatch builds

The two earlier Dispatch builds ci.yaml's dispatch-two-builds job runs beside this tree
(.github/workflows/ci-job-dispatch-two-builds.yaml): the previous build, the newest legion-envoy-v*
release in main's history, and the first-rollout build, the release that job pins by its commit
(FIRST_ROLLOUT_COMMIT). That job restores each, builds it on a miss, and saves neither:
ci-caches.yaml's dispatch-builds job fills both in main's scope, which every pull request and merge
group reads. That job saved them itself before, in the scope of its run's own ref, where a merge
group's entry is read by no later run and a pull request's by that pull request alone: on 2026-11-23
25 such entries held 12.2 GB of the repository's cache and main held none, and on 2026-11-22 308 of
351 successful dispatch-two-builds jobs built the previous release again (107 s at the median, 11 s
to restore it). Each key is the key that job restores, from the same steps: the previous build's
commit from build-dispatch-build.sh, the first-rollout commit from that job's own env, its one pin
in CI, read by the fill rather than copied. Each is looked up first, so a run after which neither
the newest release nor the script changed builds nothing. The dispatch-builds job runs on each push
to main and again once release-envoy-listener.yaml has tagged a release (the `only` input,
.github/ci-notes/ci-caches.md#when-the-workflow-runs-and-why-it-has-no-paths), so the release that
pull requests and merge groups resolve after the tag is filled within minutes of it. The
dispatch-builds job runs on ubuntu-24.04, the runner dispatch-two-builds runs on.

The job resolves the previous build's commit with the same step as dispatch-two-builds, so its key names the commit that job restores.
It reads the first-rollout, base and keyed-write rollback commits from dispatch-two-builds' pins; that job's resolve step also checks that the first-rollout release's tag names its pin.
The keyed-write rollback build uses the previous-build cache family and path, because the cache version includes the path, so the restore and save keys match dispatch-two-builds' rollback restore.
After a miss saves it, the job moves that directory aside so the previous build's own restore and build start from an empty path.
One release build on a miss took 107 s at the median and 118 s at the 90th percentile in dispatch-two-builds on 2026-11-22, and the base release took 84 s in job 149133679547 of run 48539021097.
At most four builds miss in one run.

## What dispatch-builds-superseded deletes

The dispatch-builds-superseded job deletes the entries of the two Dispatch builds this repository
keeps no more, on main, once dispatch-builds has looked its keys up. For each build it keeps main's
entry under the key dispatch-builds found or saved, and every main entry created after it, which a
run that resolved a newer release beside this one saved (a release's dispatch-builds run can overlap
a push's). It deletes the main entries created before it, of an older release or an older script,
and every entry of that build, runner and architecture on any other ref, which only that ref's runs
could read: the entries dispatch-two-builds saved in its runs' own refs before it stopped saving.
That is a retention choice, not a proof that nothing reads them: a pull request whose merge base is
older than main's newest release still resolves the older release, misses, and builds it (107 s at
the median), as most runs did before. A run that is downloading a deleted entry at that moment gets
a cache miss: actions/cache/restore warns and the job builds the release, slower but not failed.
Main alone: dispatch-builds saves nothing on another branch. None is deleted unless the kept key is
among main's entries and has the shape dispatch-builds gives it (the build, the runner's OS and
architecture, the script's 64-hex hash, the 40-hex commit), from which the job's delete step takes
the prefix it deletes under; the entries come from GitHub newest first and that step reads every one
of them, so "created before" is GitHub's own order. The safety of envoy-infra-superseded, for the
same reasons (cache-superseded.sh).

## The elan home

Two restores read the elan home: the Lean legs of ci-job-formal-models.yaml, which ci.yaml's
formal-models calls, and ci-results.yaml's job formal-models, where a program check names a Lean
model. Both restore the same elan home today. The airlock's `lean-toolchain` names the only Lean
toolchain, so both restores and ci-caches.yaml's elan job hash that file. If a second model needs
another Lean toolchain, add its key to both restores and to the elan job.
The key includes the runner's architecture because elan and the toolchain are its binaries.
The elan job runs no setup-go and fills no Go family. install-elan puts elan under $RUNNER_TEMP/elan and
`lake build` downloads the named toolchain into it on a miss, which is the whole of what is saved.
The elan job runs on ubuntu-24.04-arm, the runner both readers use at both depths.

## The two fuzz corpus families

Two jobs keep the Go fuzz corpus of the models, each in a family of its own.

ci-job-formal-models.yaml's legs, which ci.yaml's formal-models calls, restore
`formal-models-fuzz-<os>-<arch>-<model>:`. The select job publishes each fuzz model's prefix: the
runner's OS and architecture and the model ID, with a colon ending the ID, so `airlock:` cannot
match `airlock-v2:`. Each leg appends its own run ID and attempt to the prefix, so a failed-only
rerun that reuses the select job's output still saves under the new attempt's key. Legs at both
depths restore the newest corpus under that prefix. Only a `deep` leg on `refs/heads/main` saves,
using the restore step's `cache-primary-key`, and the one deep run of main these legs have is a
deep dispatch of ci.yaml on main. A branch's deep
dispatch restores but leaves no entry.

ci-results.yaml's job formal-models restores its family `models-fuzz-corpus-<os>-<arch>-` at both
depths, where a model fuzzes, and saves it at the depth deep alone: the schedule's save is main's,
and a branch's deep call saves to that branch's cache scope, which main does not read.

Nothing prunes either family. GitHub evicts an entry no run has read for 7 days, and a restore
reads only the newest entry of a prefix, so a family holds about a week of entries for each ref
that saves.

## The entry the changes job restores

The configured planner in `changes` restores the shared Bazel repository cache and passes setup-bazel
no cache input, so it starts no remote cache; it has no separate `changes-git` cache or companion fill workflow.
`bazel-shards plan` runs bazel-diff between base and head on pull requests and stores no diff
result between runs. Merge groups, schedules and ordinary dispatches request the full eligible population.

## The Bazel caches

Every job of ci.yaml that runs Bazel sets it up through `.github/actions/setup-bazel`, which configures a repository cache (`--repository_cache`) at `/tmp/legion-bazel/repository-cache` and restores it from the Actions cache.
[Why the caches are at /tmp/legion-bazel](#why-the-caches-are-at-tmplegion-bazel), at the end of this section, says why that path and not one under `runner.temp`.
`.github/workflows/ci-caches.yaml` fills it on every push to main (and on a workflow_dispatch with `only: all` or `only: bazel`) in three jobs: `bazel-units`, `bazel-repository` and `bazel-superseded`.

No job sets, restores or saves a Bazel disk cache.
The remote cache in S3 ([The remote cache](#the-remote-cache)) holds the builds and test results a job reuses, for main, merge groups and pull requests alike, so no job of ci.yaml saves a Bazel entry in the Actions cache.
Rule 14's `check_no_bazel_disk_cache`, which `check_cache_round_trip` calls, refuses an `actions/cache` step of any workflow or local action that names a Bazel disk cache: a key of the bazel-disk family, or the path `/tmp/legion-bazel/disk-cache`.
It reads the key and the path as written, and with each `${{ inputs.<name> }}` replaced by the input's default or by the value a call gives it.

The repository cache is shared per OS and architecture, one entry per platform (`bazel-repository-<os>-<arch>-<sha>`, restored with prefix `bazel-repository-<os>-<arch>-`).
Every job on a platform resolves its external repositories from the same `MODULE.bazel` and `MODULE.bazel.lock` (the Go SDK, Go modules, Bun binary and workspace packages, `rules_go` and `gazelle`), so one repository cache per OS and architecture serves them all: two entries (`Linux/ARM64` and `Linux/X64`, about 280 MB each, beside the one of [the repo contents cache](#the-repo-contents-cache) for Linux/X64, about 760 MB), where one for each of the 49 jobs would hold the same repositories 49 times.
A job whose build needs an external repository the shared entry lacks downloads it.
The repository cache is restore-only outside the fill: merge groups, pull requests, schedules and dispatches restore it and save nothing.

`bazel-units` runs `bazel/cache-fill.sh platforms`: one `(os, arch, runner, repo_contents)` leg per distinct OS and architecture across the jobs that restore the repository cache and `changes`, where `repo_contents` says whether any of those jobs also restores the repo contents cache.
`bazel-repository` runs one leg per platform via `bazel/cache-fill.sh repository <os> <arch>`, which empties the repo contents cache, runs `bazel build --config=ci --keep_going --nobuild //...`, then, on the platform the `changes` job runs on, `bazel mod graph --output=json` (the module graph bazel-diff reads in `changes`, whose module archives, rules_jvm_external's among them, no `--nobuild` analysis fetches), and `--nobuild` for every distinct `--config=<x>` batch used by jobs on that platform, then prunes the downloads (`content_addressable/`) to entries touched or written during that fill, and saves the repository cache, and, where the leg's `repo_contents` is true, the repo contents cache as a second entry.
Every leg names the contents cache with setup-bazel's `repo-contents: 'name'`, which writes the rc line without restoring the last entry, since the fill deletes it before its first fetch; a leg whose platform no job restores it on saves none.
`bazel-repository` runs configured `--nobuild` analysis rather than `bazel fetch --all`, which pulls foreign-platform toolchains no Linux runner uses: `--nobuild` executes zero build actions, resolves every toolchain and `select()` branch for the host platform, and updates repository cache mtimes so the working-set prune keeps what these commands read.
Since the emptied contents cache holds no repository, the fill fetches each one afresh, so every download a repository needs is read again and kept.

`bazel-superseded` needs `bazel-units` and `bazel-repository`, and runs `.github/scripts/cache-superseded.sh commit` once for each platform's base `bazel-repository-<os>-<arch>`, and for `bazel-repo-contents-<os>-<arch>` where the platform's `repo_contents` is true, keeping each base followed by `-<sha>`.
The `-` after a base separates architectures, so one platform's run deletes none of the other's entries.

### The repo contents cache

A job that sets `repo-contents: 'true'` on setup-bazel gets `common --repo_contents_cache=/tmp/legion-bazel/repo-contents` in its `~/.bazelrc` (`home-rc.sh`) and restores that directory from its own entry, `bazel-repo-contents-<os>-<arch>-<sha>` (restored with prefix `bazel-repo-contents-<os>-<arch>-`), which the fill saves beside the repository cache.
Bazel keeps each fetched repository whose rule calls itself reproducible there.
The place under `/tmp` needs Bazel 8.8.0 or later in the 8.x line, or 9.2.0 or later in the 9.x line: linux-sandbox gives each action a private `/tmp`, and only from those releases does Bazel mount the repo contents cache into it ([bazelbuild/bazel#29649](https://github.com/bazelbuild/bazel/issues/29649)); before them a sandboxed action intermittently missed a repository read through the cache, on a remote-cache miss. `.bazelversion` pins 8.9.0, so a move to 9.0 or 9.1 would bring that back.
Every other job names an empty path, `common --repo_contents_cache=`, which turns the cache off, and restores the repository cache alone; Bazel 8.9.0's default is already off (`bazel help build`: `--repo_contents_cache (a path; default: "")`), and Bazel 9.0.0's, which is on at `<repository cache>/contents`, stays off for them.
Gazelle 0.54.0's `go_repository` returns `repo_metadata(reproducible = True)` for a module with a version and a sum, which every repository `go_deps` makes has, and so does its `go_repository_tools`, the repository that compiles gazelle and `fetch_repo` with the Go SDK; a registry archive with an integrity is reproducible too.
A job links each of these out of the cache instead of extracting its archive and running gazelle over it, or, for the tools, compiling them.
Without the cache every daemon-go race job fetched them all: Bazel's profiles of [run 49477647685](https://github.com/cybermonklabs/legion/actions/runs/49477647685) show 4.6 to 8.1 s of repository fetching in setup-bazel's runtime-inputs build, 18 to 24 s in bazel-test's first `bazel run` of bazel-shards, 20 s of which waited on `go_repository_tools`, and 23 to 28 s in the analysis of the leg's tests.

Bazel finds an entry by the rule's definition, its attributes and the values of the environment variables the rule declares (`environ`).
`go_repository_tools` declares `GOCACHE`, `GOPATH` and `GO_REPOSITORY_USE_HOST_CACHE`, and reads the first two only when the third is `1`, which no job sets.
setup-bazel's `export-go-env` exports `GOCACHE` and the fill sets none, so a job missed the fill's entry for the tools and compiled them again: that `bazel run` fetched for 15.8 to 20.7 s in [run 49481764581](https://github.com/cybermonklabs/legion/actions/runs/49481764581), which had the contents cache and not the two lines below, and for 0.5 to 0.8 s with them.
So `home-rc.sh` also writes `common --repo_env=GOCACHE=` and `common --repo_env=GOPATH=` in every job, which give the repository rules of every job and of the fill one empty value of each.
`--repo_env` reaches repository rules and module extensions alone, not actions or tests, and `MODULE.bazel.lock` records no extension that reads either variable.

`bazel/cache-fill.sh repository` deletes the repo contents cache before its first Bazel command, so the entry it saves holds the repositories that fill fetched and no other, and it prunes only `content_addressable/` of the repository cache by its stamp, since a contents entry holds no `file` to compare.
The fill of [run 49529174555](https://github.com/cybermonklabs/legion/actions/runs/49529174555) (a branch's `only: bazel` dispatch) left 2.9 GB, 2.6 GB of it contents, saved as one entry of 766 MB on Linux/X64 and 759 MB on Linux/ARM64, where the entry without contents is 281 MB and 276 MB; every job that asks for the contents runs on Linux/X64, so the fill now saves no ARM64 contents entry.
Bazel re-hashes a file it takes from the repository cache's downloads, but uses a repo contents entry as it stands once its recorded inputs match, so the entry is trusted unverified: only main's fill saves into the scope merge groups and pull requests restore from, and a fork's pull request can save only into its own merge ref's scope.

Only some jobs ask for the cache because its restore costs every job that restores it, and only a job whose analysis fetches many Go repositories gets that time back.
Three job shapes ran their real job's setup and Bazel command with `--nobuild` on one commit, twice before that fill ([49529439172](https://github.com/cybermonklabs/legion/actions/runs/49529439172), [49529451001](https://github.com/cybermonklabs/legion/actions/runs/49529451001), plus two runs without the CPU step) and twice after it ([49530016995](https://github.com/cybermonklabs/legion/actions/runs/49530016995), [49530008358](https://github.com/cybermonklabs/legion/actions/runs/49530008358)); medians, setup-bazel and the analysis together, since the restore is part of setup-bazel.
The before runs restored main's older repository cache and the after runs the branch's fresh fill, so the analysis column also counts downloads main's entry lacked; the restore column compares like with like:

| Job shape (runner) | Restore, without → with | setup-bazel and analysis, without → with | Change |
| --- | ---: | ---: | ---: |
| envoy-go-build's services build (ubuntu-24.04) | 3.0 → 13.6 s | 54 → 43.5 s (analysis 32 → 6 s) | −10.5 s |
| a browser shard's data build (ubuntu-24.04, `container:`) | 3.2 → 14.1 s | 77.5 → 49.5 s (analysis 47 → 18 s) | −28 s |
| contracts (ubuntu-24.04-arm), few repositories | 3.2 → 20.0 s | 30 → 44 s (analysis 6.5 → 6.5 s) | +14 s |

The runners' CPUs differed (AMD EPYC 7763, 9V45 and 9V74, Intel Xeon Platinum 8370C and 8573C, and Neoverse-N2 and -V3); the one same-model pair, contracts on Neoverse-N2, moved from 29 and 31 s to 42 s.
The `container:` job links the entries a bare fill saved, as the analysis time shows.
The five daemon-go race jobs, from setup-bazel's restore of the repository cache to the start of the execution of the leg's test command (the restore, runtime-inputs, bazel-test's bazel-shards list, its bazel-cache build and the test command's restart and analysis), each run on the same daemon sources with every compile a remote cache hit:

| Job | No contents cache ([49477647685](https://github.com/cybermonklabs/legion/actions/runs/49477647685)) | Contents cache ([49481764581](https://github.com/cybermonklabs/legion/actions/runs/49481764581)) | And the two `--repo_env` lines ([49485061489](https://github.com/cybermonklabs/legion/actions/runs/49485061489)) |
| --- | ---: | ---: | ---: |
| share 1 (cmd/legion) | 83.4 s | 61.4 s | 54.4 s |
| share 2 (`daemon_group1_test`) | 77.2 s | 67.1 s | 53.7 s |
| share 3 (`daemon_group2_test`) | 84.4 s | 79.5 s | 44.4 s |
| share 4 (`daemon_test`) | 90.9 s | 80.8 s | 48.1 s |
| rest and merge-order | 70.9 s | 59.4 s | 50.3 s |

Over the five jobs that is 155.9 s less, and each run executed the same 7,858 test names of internal/daemon.
The repository fetching left in the analysis of the leg's tests, 5.9 to 9.8 s, is Bazel checking each entry's recorded inputs and linking it.

So the daemon-go jobs, the dispatch-browser jobs and envoy-go-build set `repo-contents: 'true'`, and the other jobs that set Bazel up (55 of the 78 in group 216's run [49487980400](https://github.com/cybermonklabs/legion/actions/runs/49487980400)) restore what they restored before.
In a run like group 216's, the five race jobs save 155.9 s, the 14 browser jobs about 28 s each if each runs the shard's data analysis, and envoy-go-build 10.5 s: about 9 runner-minutes.
With the cache in every job, the shape of contracts would add 14 s to each job that fetches few repositories.
Not measured: the three daemon-go jobs that are not race jobs, and the browser jobs other than the shard, which build the same data.

### The downloader config

`.github/actions/setup-bazel/home-rc.sh`, which the action runs, writes `$RUNNER_TEMP/bazel-downloader.cfg` and names it in `~/.bazelrc` by its absolute path, `common --downloader_config=<path>`, beside the repository cache.
Its two `rewrite` rules match one URL alone, the GitHub release asset that the `rules_jvm_external` 6.3 [registry entry](https://bcr.bazel.build/modules/rules_jvm_external/6.3/source.json) names: the first sends the download to `mirror.bazel.build/` followed by that URL, and the second to the URL itself.
This note writes no whole release-asset address, because `.github/scripts/check-ci-tools.sh` reads one under `.github/` as an install that no row of `.github/ci-tools.yaml` names.
Neither replacement names a scheme, so Bazel gives each the URL's own (`UrlRewriter.prefixWithProtocol`): `https` for the registry's URL.
Bazel's downloader tries the two in that order, the order of Bazel's own [`bazel_downloader.cfg`](https://github.com/bazelbuild/bazel/blob/8.9.0/bazel_downloader.cfg), and every other URL stays as it is.
The module is in the dependency graph, that registry entry names the GitHub release asset alone, and GitHub's release-asset host can refuse that download (`GET returned 618 jwt:jwt-not-provided`).
The mirror serves the same bytes, whose SHA-256 is the registry's integrity for 6.3 (`c18a69d784bcd851be95897ca0eca0b57dc86bb02e62402f15736df44160eb02`).
Bazel holds the bytes of either URL to that integrity, and a download that succeeds logs nothing.
A URL that fails logs `Download from <url> failed`, one that serves other bytes logs it with `Checksum was <digest> but wanted <digest>`, and the downloader tries the next URL; a download that no URL serves fails the fetch.
A repository cache entry is keyed by that SHA-256, so an entry the mirror filled is the entry GitHub would have filled.

The path is absolute because Bazel resolves a relative `--downloader_config` against each command's workspace.
Bazel 8.9.0 resolves it against the workspace root before it reads the file (`UrlRewriter.getDownloaderUrlRewriter`), so a command run outside any workspace, with this line in `~/.bazelrc`, exits 37 ([bazelbuild/bazel#32462](https://github.com/bazelbuild/bazel/issues/32462)); every Bazel command of CI runs in a checkout or a worktree.
`bazel-shards plan` hashes the base commit with bazel-diff in a detached worktree of its own (`tools/bazelci/cmd/bazel-shards/git.go#impactedTargets`), and bazel-diff, which it runs without `--noBazelrc`, starts Bazel there in the job's environment, so Bazel reads `~/.bazelrc` there as it does in the checkout.
`common` reaches `mod`, `query` and every other command in both, with or without `--config=ci`, and no module or lock file of either commit changes.

When a change makes the graph select another version of `rules_jvm_external` and GitHub refuses that version's URL too, add the two rules for that URL beside the 6.3 rules, and neither move nor replace the 6.3 rules.
`bazel-shards plan` hashes a commit of `main` as the base with the head's setup, so while `main`'s graph selects 6.3 the base still fetches the 6.3 archive, and a head without the 6.3 rules sends that fetch back to GitHub, which can fail its own `changes` job.
Remove the 6.3 rules once `main`'s graph no longer selects 6.3.
GitHub refuses the 6.3 URL often but not every time, so a fetch that GitHub serves does not show that the refusals ended.

`.github/actions/setup-bazel/downloader-config.test.sh`, a harness of the `test` job after its `setup-bazel` step, holds the routing and the integrity above with the pinned Bazel.

### Test-result inputs and execution evidence

The ci configuration reuses a test result whose action inputs match.
The Go, shell and Bun test macros add `external` to `requires-network` and, by default, `no-sandbox` or `local` targets.
The Go and shell macros and `with_tools_test` can opt out for `no-sandbox` or `local`; the Bun macros cannot.
This also covers the network-only image-package check, both moves-tool suites, the sessions Bun suite and envoy-client's long suite, whose remote dependencies are not represented by the sandbox.
`.github/actions/bazel-test` supplies `LEGION_TEST_RUNTIME_ID`, and `.bazelrc` passes it through `--test_env`, so the job's runtime identity is an input of every test action the ci configuration runs.
The identity is the hash of `.github/ci-images.yaml` and `.github/ci-tools.yaml`, which contain the service images' immutable digests and runtime-tool versions, and of `.bazelrc`'s option lines (`grep -Ev '^[[:space:]]*(#|$)'`), since no test holds that file and an option that changes only how Bazel runs a test (its spawn strategy, its sandbox) is in no other part of the key.
Thus changing a service image, even at the same connection address, changes the test action key, and so does any option edit of `.bazelrc`; a comment or a blank line does not.
The calling workflow file is not part of it: a workflow edit changes a test's key only through an input of that test (the file in its data, a `--test_env` value, a pin of those two files).
A change to either pin file or to an option line of `.bazelrc` changes the identity of every caller.
The identity includes no run id or service container id that changes on every run.
Linked NATS server code and its version are already Go dependencies in the test action key.
A job-managed NATS service's image is a digest its workflow names, which this identity does not hold, so the tests of such a service stay `external`.
Tests that install or reach a standalone server outside those declared inputs remain `external`; no installed server is run or silently substituted while forming the key.
The service addresses, normal test environment, flags, sources, dependencies and declared data are Bazel inputs too.
These inputs invalidate a result when a pin changes.
For a test of a server the job starts, a matching key does not make a result eligible for reuse: the key holds nothing of that server's state (its roles, its rows, whether it answers), so a pass taken on one run says nothing of the same server on a later run.
So a test that uses the job's Postgres, through `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL` or `LEGION_TEST_PG_DSN`, carries `external` and executes on every invocation; the Bun suites that reach the job's NATS service through `LEGION_TEST_NATS_URL` run outside the sandbox and are `external` already.
That `external` may come from the target's own declaration, from the target a part inherits its tags from, or from `bazel/sh/defs.bzl#test_tags`, which adds it to a `no-sandbox` or `requires-network` target; each protects the test alike.
A part (`bazel/go/defs.bzl#go_test_part`) takes its target's tags unless it gives its own, which replace them, and either set passes through `test_tags`.
So a part whose tests use the service and that gives its own tags still carries `external`, named among them or added by `test_tags` for a `no-sandbox` or `requires-network` tag among them.
A part of such a target whose own tests use no service gives an empty list, `tags = []`, so that its result may still be reused.
A test whose target starts its servers itself is eligible for reuse on the terms of every other test: its target names them in `services` (`bazel/go/services.bzl`), its action starts them from the pinned binaries in its runfiles and stops them, and it runs under linux-sandbox with `block-network` ([The sandbox](#the-sandbox)), so it reaches no server and no address outside its declared inputs.
Such a target reads no job's server: one that names `job_services` keeps `external` (`bazel/go/defs.bzl#service_test_tags`), and so does one tagged `requires-network`; one tagged `no-sandbox` or `local` keeps it unless it opts into caching with every input declared and any services target-owned.
Neither a test's duration nor a comparison of its own results is a condition of its eligibility.
A daily uncached comparison is being added in its own pull request; it will run every target and name each result that differs from the cached one.
A server test drops `external` as soon as its target starts its own servers inside its action and reads nothing else, by naming its `services` and deleting its `no-sandbox` and `requires-network` tags.
`no-sandbox` alone exempts no test for good: a test that reads files outside its runfiles declares them instead, and only a test whose purpose is to observe something outside the tree, a live service or the runner itself, keeps `external`.

The additional service-input contract uses three variables, each `v1:sha256:<64 lowercase hex>`.
The digest is SHA-256 of UTF-8 JSON with recursively sorted object keys, compact separators and ASCII escaping, including a `schema: 1` field.
`//tools/bazelci/inputidentity` exports the shared Go encoder (`Canonical` and `Identity`).
`//tools/bazelci/cmd/runtime-inputs` projects the runner and service inputs using it:

- In a job that uses the remote cache, after restoring the repository cache and starting the remote cache, `setup-bazel` builds the program once with Bazel's pinned Go SDK and copies it to `$RUNNER_TEMP/legion-runtime-inputs/runtime-inputs`.
  It calls `runner` once and writes `LEGION_RUNNER_TOOLS` plus the identities of no services to `GITHUB_ENV`.
  A job that uses no remote cache skips this build: it reuses no test result from another run, so its tests need no identity.
  Query-only and installation-check jobs use none, and neither does a run from a fork or Dependabot, which gets no cache secret.
  The runner key holds executable bytes, their loader-resolved library bytes, Git's exec-path helpers and init templates, and GCC's explicitly resolved helper programs and support objects.
  It does not scan every system library or walk GCC's entire directory; Git's hard-linked helper aliases share one content read.
  The PostgreSQL repository separately resolves the declared clients with their bundled libpq, watches the exact host libraries and loader mapping, and declares `host-runtime.json` with their byte digests as a test input.
  This covers client 18 even when a different client is on the host PATH, without hashing unrelated host libraries in every setup job.
  These identities record actual content, not version banners or a weekly runner image name.

- `services` takes `toJSON(job.services)` with `--services-json` and prints `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS`.
  Image identity holds each service's pinned manifest reference and the actual platform image digest read from its container.
  Settings hold the actual command, entrypoint, sorted environment, user, working directory, health check and resource/security settings from Docker.
  Container IDs are lookup handles only; IDs, hostnames, networks, published ports and connection addresses are absent from the identities.
  With `--bazelrc <absolute path>` it prints nothing and writes the two identities to that file as `test:ci --test_env=NAME=value` lines, replacing the file only when both are computed.
  A step that starts a job's services runs it as `bazel run //tools/bazelci/cmd/runtime-inputs -- services --bazelrc "$RUNNER_TEMP/runtime.bazelrc" …`, and each test step then runs `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`.
  The lines are `test:ci`, not `test`: `--config=ci` on the command line expands the `test:ci --test_env=NAME` line in `.bazelrc`, which takes the client's value, after every plain `test` line of every rc file, and before the `test:ci` lines of a `--bazelrc` file; so the file applies only to a command that passes `--config=ci`.
  Browser shard jobs build the program in their own step, with or without the remote cache, and call `browser <lane>`, which reads the contracts and generated API documents the job builds, the container image and options, the leg's tools and the container's PostgreSQL server, and prints the same two assignments `services` prints.
  They write those `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS` assignments to `GITHUB_ENV` before the browser step; `.bazelrc` forwards those client values into the tests.
  Other jobs keep the identities of no services until they declare their own service inputs.

- `--images-json` and `--settings-json` take named JSON objects for services outside `job.services`.
  Those declarations name immutable image bytes and effective settings, never connection coordinates.
  Names must not duplicate a job service.
  The Dispatch browser shard job writes its service `dispatch-browser` with the same program's `browser <lane>` kind, which reads the contracts, the generated API files, the leg's tools and the container's PostgreSQL server with the same readers as `runner`; the web app and the Go programs the legs run are Bazel outputs the targets declare, so no projection reads them.

- `.bazelrc` passes all three keys under `--config=ci`.
  The API targets inherit `LEGION_RUNNER_TOOLS` too (`env_inherit`), and not the two service keys: Bazel takes an `env_inherit` variable from the client environment over a `--bazelrc` file's value, and `runner` writes the identities of no services into the client environment.

Service JSON must be well-formed Unicode: invalid UTF-8 and unpaired UTF-16 surrogate escapes are refused before decoding can replace them.

These keys invalidate inputs but confer no cache eligibility.
The `cacheable` argument of the Go macros, shell `harness_test` and `step_test`, and `with_tools_test` opts a target out of the `external` that `no-sandbox` or `local` adds; the full-lane and pull-request browser shards use it.
It never lifts the `external` of a target that reads the network (`requires-network`) or a job's server (`job_services`, which a part of such a target takes too).
A test of a job's server keeps `external` until its target starts that server itself.
The URLs of the job's servers reach a test only through its macro, which adds them to its `env_inherit`: every one to an `external` target, and to a Go service owner those of its `job_services` alone (`bazel/go/services.bzl#JOB_URLS`); a `harness_test` service owner, always `block-network`, takes none. `go_test`, `go_test_part`, `harness_test`, `step_test`, `job_steps_test`, `bun_test` and `bun_script_test` all do so, and neither `.bazelrc` nor a configuration's flags in `.github/ci/configurations.json` pass them to a test, so a target whose result may be reused reads none.

The BEP artifact retains reused logs but records their provenance in `test-results.jsonl`.
Only results with neither `cachedLocally` nor `executionInfo.cachedRemotely` become this run's Go execution events.
A Go result is a `go_test`'s, or a `service_test`'s whose own `<name>_inner` is a `go_test`; the leg's `go-targets.txt` lists those labels, and a shell `service_test` is not among them.
The CPU wrapper is not executed on a cache hit, and its old CPU evidence is not replayed.
`docs/testing/which-tests-a-ci-job-ran.md` explains the distinction.
A reused result keeps its undeclared outputs: on a local hit and on a disk-cache hit in a new output base, Bazel 8.9.0 lists `test.outputs/<file>` among the result's `testActionOutput` and writes it under the target's testlogs directory, so the pack targets' tarballs are under `test.outputs` whether the result ran or was reused.

### The sandbox

Each CI job that builds or tests runs Bazel's sandboxed actions under linux-sandbox: `.github/actions/setup-bazel` allows the unprivileged user namespaces it needs, which Ubuntu 24.04's AppArmor refuses until `kernel.apparmor_restrict_unprivileged_userns=0`, and once it has one it adds the option lines of its `sandbox.bazelrc` to `~/.bazelrc` (`build --spawn_strategy=worker,linux-sandbox,local` and the socket blocks below).
Each Bazel command a later step of the job runs reads `~/.bazelrc`, since none passes `--nohome_rc` or `--ignore_all_rc_files`: a unit's tests and builds, `bazel run` steps, the planner's queries, and bazel-diff's `info`, `query` and `mod` in the planner's worktree of the base commit.
The base commit's commands read the lines harmlessly: a Bazel over any tree accepts plain options, and those commands run no sandboxed action (`tools/bazelci/cmd/bazel-shards/base_hashes_test.go` hashes a base that defines none of the head's lines under the job's home rc).
They are plain option lines, not a config of the checkout's `.bazelrc`, for two readers: a developer runs `--config=ci` too (`docs/testing/running-tests-with-bazel.md` gives the planner's plan and list that way), on machines with no linux-sandbox, where the pin would stop every command at its start; and a CI job runs Bazel over older trees too (the planner's hashing of its base, an older commit's build), whose `.bazelrc` defines no config of this change, and a `--config` that names an undefined config stops Bazel there.
`.bazelrc` disables network access by default for sandboxed build and test actions. Under linux-sandbox, an untagged action and one tagged `block-network` each get a network namespace whose one interface is its own loopback.
Such an action reaches no address outside the runner, nor a server a job runs on the runner's loopback, such as the job's Postgres on 127.0.0.1:5432, and each port its own servers take is free whatever else runs on the runner. An action that must read the network is tagged `requires-network`; a Go service owner that names `job_services` gets that tag automatically and remains `external`.
An action tagged `no-sandbox` or `local` runs under `local`.
linux-sandbox mounts all but an action's own directories read-only, so where `export-go-env` exports `GOCACHE` and `GOMODCACHE`, which `.bazelrc` passes to the tests, `setup-bazel` writes `--sandbox_writable_path` for each to `~/.bazelrc`: a test that runs `go` writes those caches, as it did under processwrapper-sandbox, and go keys each entry by its inputs, so no write reaches a result.
A read-only mount stops no `connect()` on a socket, so `sandbox.bazelrc` also blocks each host socket that reaches past the network namespace, whether or not the runner has it yet (`--sandbox_block_path` accepts a path that does not exist): Docker's (`/run/docker.sock`, which `/var/run/docker.sock` names too), the system bus, systemd-resolved's and Postgres's directory.
It blocks them by path rather than hide `/run` under a tmpfs, since `/etc/resolv.conf` links into `/run` and the tests tagged `requires-network` that run in the sandbox resolve names through it.
The sandbox is a test input: `setup-bazel` adds `test --test_env=LEGION_TEST_SANDBOX=linux-sandbox-<digest>` (`.github/actions/setup-bazel/sandbox-rc.sh`), the digest being the first 12 hex digits of the SHA-256 of `sandbox.bazelrc`'s option lines, so a result made under another sandbox, where a test can pass that fails under linux-sandbox, or under other options of `sandbox.bazelrc`, is never served to a run under these.
The script cuts each line at its first `#`, where Bazel starts a comment unless the `#` is quoted or escaped, drops the spaces around it, and hashes the option lines left, in their order.
It refuses, naming the line, an option line with a quote and any line with a backslash, under which Bazel would read the file otherwise, and it fails rather than write a key without a digest.
So a change to a comment or to that spacing leaves the digest alone; it re-keys only the tests that hold the file itself, such as each job's steps target.
The `--sandbox_writable_path` lines are outside the digest: the paths they name are the values of `GOCACHE` and `GOMODCACHE`, which `.bazelrc` passes to the tests (`test:ci --test_env=GOCACHE`), so they are in each test's key already, and a path left read-only fails the test that writes it rather than letting it pass wrongly.

Bazel registers linux-sandbox only where it can make those namespaces.
With no strategy named, it then runs sandboxed actions under processwrapper-sandbox, which ignores `block-network`, and says nothing.
The pin turns that fallback into a refusal: Bazel 8.9.0 stops before the build with `'linux-sandbox' was requested for explicit default strategies but no strategy with that identifier was registered`.
`setup-bazel` fails earlier still, in every job where `unshare --user` fails, a container job's included, and adds the lines only after that check.
A container job, the browser shards and alone legs, cannot set the host's sysctl, and Docker's defaults refuse linux-sandbox what it needs.
Their container options in `.github/workflows/dispatch-browser.yaml` add three, and Bazel 8.9.0's own `linux-sandbox` fails in that container without each one (measured in the CI image as uid 1001, each option removed alone):

- `--security-opt seccomp=unconfined`: Docker's default seccomp profile refuses the namespaces; without it `clone` fails with `Operation not permitted`, and so does `unshare --user`.
- `--security-opt apparmor=linux-sandbox`, the profile Ubuntu 24.04's `apparmor` package ships for Bazel's linux-sandbox: Docker's default profile denies `mount`, and without it the sandbox's first `mount` fails with `Permission denied`. On a host that restricts unprivileged user namespaces, as GitHub's Ubuntu 24.04 runners do, this profile is also what allows one.
- `--security-opt systempaths=unconfined`: Docker masks parts of `/proc`, and the kernel refuses a new procfs over a masked one; without it the sandbox's `mount /proc` fails with `Operation not permitted`.

`//tools/testservices/sandboxcanary:sandboxcanary_test` is tagged `block-network` and fails where its action shares a network namespace or reaches a socket of the host. `//tools/testservices/sandboxcanary:default_network_canary_test` runs the same checks without `block-network`, so it checks the sandbox's default.
Each fails when an interface other than loopback is up, when it reaches an address or a resolver outside the runner, when one of those sockets accepts a connection, and when 127.0.0.1:5432 answers before it listens there itself; that last row can fail only in a job that runs a Postgres on the runner's loopback.
Both are tagged `external`, since what they observe is the runner, which no key holds, and `manual`, since a machine whose Bazel runs no linux-sandbox fails them with nothing wrong; text-checks names both among its patterns (`.github/ci/configurations.json`).

### Native evidence readers

`tools/bazelci/bep.Read` and `ReadFile` return no usable stream on a parse or read error.
The artifact-pair readers and `bazel-cache ran` keep that strict behavior, including refusal of a cut compact log or files from two invocations.
`bep.ReadPrefix` instead returns fully validated earlier events together with the first error, without skipping an invalid event.
On a non-EOF read error, it discards the unterminated suffix, even valid JSON, and preserves the error for `errors.Is`.
Only EOF accepts a complete final JSON object without a newline.
It is for retaining native failure evidence, not accepting partial cache artifacts.
`bep.ReadPrefixObserved` uses that same parser and calls its read-only observer only after each event validates and the event count increments.
An observer error returns that validated prefix and the original error, without reading later events.

`bazel-cache verdict --requested LABELS [--command test|build] BEP` reads one native BEP file without an execution log, reports or credentials.
`LABELS` is the consumer's explicit, already-expanded selection artifact: one label per line, exactly as the native events name it; blank lines and lines starting with `#` are ignored.
The JSON stdout object gives an overall `outcome`, evidence `complete` flag, `reasons` and the requested `targets`, each with its configuration outcomes and reasons.
All reported outcomes (`PASS`, `FAIL`, `INCOMPLETE`) exit 0; command/output errors exit 1 and usage errors exit 2.
A caller must read the JSON outcome, never interpret an arbitrary nonzero command exit as a proven check failure.
A nonempty native `BuildStarted` command must match `--command`, which defaults to `test`; a mismatch leaves the invocation incomplete.

A confirmed failed test attempt or target build remains `FAIL` after a passing retry, a missing requested target or a truncated suffix.
Native failed/timed-out/flaky test statuses and nonzero check-action exits are failure evidence; an invocation's nonzero `BuildFinished` alone is not.
Missing or aborted payloads, unknown statuses without other failure evidence, missing configurations, test runs/shards/attempts or invocation end leave evidence incomplete.
In `test` mode, a test target needs its summary and all native attempt identities, not just a successful build or shard.
In `build` mode, a compile-only test target with one successful own build completion and no announced test execution needs no test events, but still needs complete build and invocation evidence.
Where test execution is present, either mode judges all its native results.
A failed native build of a test target is its terminal `FAIL` when no test result or summary was announced: Bazel posts neither for a test that failed to build.
A summary's attempt count must equal Bazel's: each shard's attempts summed across runs, the largest of those totals.
An empty requested file does not prove that selection completed.
Reasons use native statuses and identities, not diagnostic matching.
This reader does not apply declared-input semantics outside BEP, prove full check selection, or establish hook timing, process cleanup or memory bounds.

On Linux, `bazel-cache verdict --requested LABELS [--command test|build] --follow --failure-marker FILE BEP` follows one existing regular BEP file with filesystem notifications.
Other platforms reject `--follow`; non-follow reads keep the contracts above.
Both follow flags are required together.
The caller supplies a unique, fresh BEP file and an invocation-local marker path; an existing empty marker is allowed for `mktemp`, but a nonempty regular marker is refused.
The marker and BEP must be separate files.
Startup input, marker-open and watch errors are command errors, not check verdicts.

The watches are installed before the first BEP read: one on the BEP inode and one on its parent directory.
A rename over the BEP name need not notify the replaced inode (under gVisor nothing reached a watch on it), so the directory watch rechecks the path's identity on each create, delete or move of an entry with the BEP's own name.
Directory-entry events with other names, including names that share the BEP's prefix, are ignored.
Loss of either watch remains an explicit error even when the path and inode are unchanged; removing a hard-link alias can cause this watch loss under gVisor.
The reader retains framing across appends without reparsing the prefix, and observes each new native completion, result or summary once with the same failure predicates as the final batch judgment.
The first confirmed failure for each requested target/configuration is appended as one JSON line with its native label, configuration, event ordinal and reasons, before any stdout verdict.
The marker is never truncated or cleared, is not reused across invocations, and is never a selection input, result cache or receipt.
A nonempty marker establishes a confirmed native failure even if later evidence is incomplete.
Writes provide ordinary append visibility, not crash persistence: there is no `fsync` deadline guarantee.

Control stdin is separate from BEP: its EOF, not the BEP file's current EOF or `IN_CLOSE_WRITE`, signals producer completion.
The caller is the only reader of control stdin and closes its writer only after the producer finishes its final append.
The reader then drains through a read begun after completion was observed, accepts a complete final object without a newline, and prints the existing JSON report once.
It never closes shared process stdin: one goroutine reads control stdin to its end of file, and where the reader returns first that goroutine stays blocked in its read in a process about to exit.
Control stdin may be any input: a pipe, a terminal, a regular file or `/dev/null`.
No status polling or sleeps drive observation.

SIGINT/SIGTERM cancellation is different from normal completion.
The reader checks cancellation before file reads and at validated-event callback entry, so already-buffered events cannot promote a new failure after cancellation.
An append already accepted before cancellation finishes synchronously.
Cancellation returns a command error without a new JSON verdict; it does not drain a backlog to obtain a post-cutoff result.
A future consumer must wait for observer exit before signaling its producer; this reader neither signals nor supervises that producer.

Unlink (including a zero link count on an inode still held open), move, path replacement, size below the read offset, loss of either watch, a move or deletion of the parent directory and notification-queue overflow are explicit BEP read errors.
The reader does not reopen a different inode, skip an invalidation, or fall back to a snapshot.
Such errors leave the final report incomplete while preserving any failure already recorded.
A fast truncate-and-regrow that restores the size before observation is not generically detectable; the contract is one unique, fresh append-only producer file.

Only follow mode adds exit 3: a typed failure identifies a confirmed native target/configuration whose marker write or close failed, including a short write.
It prints that identity and the I/O error on stderr and no stdout JSON, even if cancellation also arrives.
Startup marker-open/watch failures remain exit 1, reported JSON outcomes remain exit 0, and flag misuse remains exit 2.
Consumers must treat this documented exit 3 as native-failure evidence, not treat every nonzero exit as `FAIL`.
SIGKILL between classification and recording is an unobserved boundary, not a guaranteed marker write.
This extension establishes no general Bazel flush bound or live observer-cutoff integration proof.

### The drill reader compares statuses and input keys

`bazel-cache ran DIR...` reads invocation directories through `bep.ReadInvocation`.
Each DIR is one invocation's directory, a captured results directory or the native `bep.json` and `execution-log.binpb.zst` pair, or a job's downloaded results artifact.
A job's artifact stands for each invocation directory in it, with or without `--diff`.
The reader ignores a historical `s3-requests.jsonl` at the artifact root.
It refuses truncated logs and files from different invocations.
Without `--diff`, it prints target statuses and, with `--compare LIST`, compares the targets that were not served against the list.

For a same-head comparison, repeat `--diff BASE_DIR` for every job artifact or invocation directory of the baseline run.
Give the current run's job artifacts or invocation directories as positional arguments:

```sh
bazel-cache ran --diff baseline/job-a --diff baseline/job-b current/job-a current/job-b
```

The comparison checks every compact-log spawn, including build actions, served actions, retries and configurations.
It uses `tools/bazelci/execlog/execlog.go#InputKey`, not action-cache digests or target statuses.
Arguments keep their order.
Environment variables, platform properties and typed inputs use the canonical key's sorted encoding.
Environment values appear only as SHA-256 digests, never as their raw values.
Each changed argument, property or typed input names its target, mnemonic and output paths, with JSON-encoded `old` and `new` values.
A typed input shows its kind, path and value.
`null` means that the argument or record is absent.

The reader groups spawns by target, mnemonic and output paths, which distinguish configurations.
It cancels equal keys with their occurrence counts before comparing a unique remaining pair.
Several unmatched actions have no unique pairing.
The reader prints them as missing or extra, with their counts and encoded key parts, rather than pairing them by log order.
Invocation order does not change the result.
Equal keys and counts exit 0.
A difference exits 1, so the command can gate the same-head comparison.
`--diff` and `--compare` are separate modes and cannot be combined.

### The remote cache

Each job of this repository's runs that builds or tests reads and writes the Bazel remote cache through `.github/actions/setup-bazel`, in R2 or in S3.
R2 is used when its four secrets are all set: `LEGION_CACHE_R2_ENDPOINT` (the bucket's S3 API host, `<account id>.r2.cloudflarestorage.com`, no scheme), `LEGION_CACHE_R2_BUCKET`, and the one read/write key, `LEGION_CACHE_R2_ACCESS_KEY_ID` and `LEGION_CACHE_R2_SECRET_ACCESS_KEY`, which a workflow passes as `cache-r2-endpoint`, `cache-r2-bucket`, `cache-r2-access-key-id` and `cache-r2-secret-access-key`.
The Pulumi stack in `deploy/cloudflare/ci-cache` writes those four secrets, and its `README.md` gives the steps to rotate the CI key.
Otherwise S3 is used, with one role: the secret `LEGION_CACHE_WRITER_ROLE`, which a workflow passes as `cache-role` beside `LEGION_CACHE_BUCKET` and `LEGION_CACHE_REGION`.
A job with some of the four R2 secrets but not all warns with the names of the empty ones and decides as with none.
Each ci.yaml job whose called job uses the cache passes the seven cache secrets by name, through one YAML anchor (`cache-secrets`), never `inherit`, which would hand the called job every secret the run can read, and grants `id-token: write`, the scope the pinned AWS credential action needs to assume the S3 role with the job's OIDC token: the `bazel-cache` permissions most jobs share, and the ci-images and worker-image jobs' own blocks, where worker-image.yaml's workflow-level block declares it for its build too.
The job `.github/workflows/ci.yaml#test` passes no secret, and of the file it calls it runs only `.github/workflows/ci-job-test.yaml#test`, which uses no cache.
The called workflows declare the seven as optional `workflow_call` secrets.
A fork's run gets no secret, and a job with an empty cache input starts no cache: either runs its requested targets uncached.
So does each call that passes no secret: docs-pages.yaml's call of docs-site.yaml, dispatch-browser-nightly.yaml's of dispatch-browser.yaml and release.yaml's of worker-image.yaml.
No list of refs narrows the cache: `deploy/aws/ci-cache/Pulumi.yaml` lets every OIDC subject of this repository assume the S3 role from `ci.yaml` and the workflows it calls (`docs-site.yaml`, the `ci-job-*.yaml` files, `dispatch-browser.yaml` and `worker-image.yaml`), and the one R2 key serves every run that receives it.
Its trust still lists the retired `cache-upload.yaml` at `refs/heads/main`; removing the artifact uploader does not change that policy.
Changing that source does not apply the IAM policy; the owner applies it separately, and until the role's trust admits a workflow, the sign-in of each of its jobs is refused.
A sign-in that does not succeed fails setup; a job that uses R2 signs in to nothing.
Setup reports `remote-cache=true` only after bazel-remote starts.

The credential action sets `output-env-credentials: false`.
The bucket's credentials reach only setup-bazel's own steps and bazel-remote's environment, never its command line, `$GITHUB_ENV` or a Bazel command: the S3 session reaches the step that starts bazel-remote, and the R2 key reaches that step and the cache decision; a later process of the job that runs as the same user can read bazel-remote's environment.
The S3 session lasts 3600 seconds (`role-duration-seconds`, the role's maximum) and bazel-remote does not renew it, so in a job that runs longer, the cache's lookups fail and their actions run on the runner, and its uploads fail, which the drain counts.
The step of `.github/actions/bazel-test` that runs the unit's Bazel commands, its queries among them, removes `ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `ACTIONS_ID_TOKEN_REQUEST_URL` from its shell before them, since the build events it writes, which the job uploads, record the client environment.
No other Bazel command of a job writes build events, and the sign-in that needs both variables runs earlier, in setup.
bazel-remote's private process log is not printed or uploaded, since its lines name the bucket.

The cache is the pinned `bazel-remote` row for the runner's architecture, fetched by `.github/scripts/ci-tools.sh`.
It listens on loopback, keeps each blob Bazel writes in its own directory, and queues the blob for the bucket; 16 uploaders send the queue to the bucket over HTTPS in the background.
For R2 it signs for the region `auto` and names the bucket in the request path, which minio-go, its S3 client, does for any host that is not Amazon's, Google's or Aliyun's.
Its check of an action result's outputs stays on (its default; no `--disable_grpc_ac_deps_check`): it answers a lookup with a result only when every output blob the result names is in its directory or the bucket, so a result whose outputs did not all upload is a miss.
With R2 it keeps each CAS blob zstd-compressed (`--storage_mode=zstd`), in its directory and in the bucket alike, where the key of a CAS blob starts `cas.v2/` and that of an action result `ac/`, a fraction of the bytes each blob costs to store and to download.
With S3 it keeps them uncompressed (`--storage_mode=uncompressed`), under `cas/`, the form the bucket's entries already have.
Bazel sends and reads uncompressed blobs either way (no `--remote_cache_compression`): bazel-remote runs on the runner, so compressing between them saves no byte to the bucket.
Bazel gets `--remote_upload_local_results=true`, a 120-second timeout for each remote call (the read of one blob is one call), three retries with at most a one-second delay, and the failure circuit breaker: once at least 10 remote calls were made in 60 seconds and more than 10 percent of them failed, Bazel rejects every later remote call of the command.
Every job that runs setup-bazel also gets `--jobs=64`, as described in [How many actions Bazel runs at once](#how-many-actions-bazel-runs-at-once).

A failing cache does not always leave a job to run its actions on the runner.
A lookup that misses or fails runs the action on the runner (`RemoteSpawnCache.lookup`).
So does a lookup when the cache's capabilities could not be read, with `--remote_local_fallback` and `--incompatible_remote_local_fallback_for_remote_cache`; without both, that fails the action.
A hit is different.
Bazel keeps its default `--remote_download_outputs=toplevel`, since steps execute binaries that a preceding `bazel build` produced, and `--remote_download_regex=.*testlogs/.*` downloads each test's testlogs for the report readers.
Every other output of a hit stays in the cache until an action on the runner needs it as an input.
If that download fails, `AbstractActionInputPrefetcher` reports the input lost, `AbstractSpawnStrategy` throws `LostInputsExecException`, and Bazel runs the command again, up to `--experimental_remote_cache_eviction_retries` times (5, Bazel 8.9.0's default, which setup keeps), and then fails it.
So a cache that fails after a hit can fail a job, not only slow it.

bazel-remote runs until the runner ends the job's processes after its last step: no step stops it, and an upload still queued then is lost.
So every job that uses the remote cache drains it at its end, whatever Bazel commands it ran and whether they passed: once setup-bazel decides that the job uses the cache, it runs `.github/actions/remote-cache-drain`, a JavaScript action whose `post:` runs `.github/actions/setup-bazel/remote-cache.sh drain`.
GitHub runs a JavaScript action's `post:` at the end of the job that ran the action, after the job's other steps and whatever their result ([`runs.post`](https://docs.github.com/en/actions/reference/workflows-and-actions/metadata-syntax#runspost)), also when a composite action ran it as one of its steps, whose own `post:` the composite action takes on ([the runner's composite actions ADR](https://github.com/actions/runner/blob/main/docs/adrs/1144-composite-actions.md), "Pre/Post Steps in nested Actions"); a composite action has no `post:` of its own.
The drain reads bazel-remote's log for the blobs Bazel wrote (ByteStream writes, CAS puts and action cache puts, less the empty blob, which bazel-remote never sends), and waits until each has an `S3 UPLOAD` line, with `OK` or the error that failed it, or an `S3 DOWNLOAD` that found it, for at most 60 seconds (`BAZEL_REMOTE_DRAIN_SECONDS`), and no longer once bazel-remote has stopped.
A blob whose every `S3 UPLOAD` line names an error, an expired session's or a refused write's, is counted failed.
An upload that bazel-remote dropped because its queue was full (`too many uploads queued`) names no blob, so the drain takes the drops off the count it waits for; a blob dropped twice is taken off twice, which can end the wait before another blob's upload finishes, and bazel-remote drops only once 1,000,000 uploads are queued (`max_queued_uploads`, its default).
When a blob is not shown finished, one failed or one was dropped, the drain warns with the three counts, never a line of the log, and the step still succeeds: a lost upload costs a later run a miss.
The runner bounds the post step by the `timeout-minutes` of the step that added it (`Timeout` in actions/runner's `src/Runner.Worker/ActionRunner.cs`), and no setup-bazel step of a job that uses the cache sets one, so only the job's limit bounds it: its wait adds at most 60 seconds to a job whose uploads stay queued, its count of the job's hits below reads each entry it served once, through one `xargs grep`, and its count of the job's downloads lists bazel-remote's directory once, through one `find`.
Then the drain prints one line of the job's remote hits, `setup-bazel remote-cache-hits: build=<n> test=<n> unread=<n>`: the action cache entries the job read (`GRPC AC GET … OK`) and did not write itself (`GRPC AC PUT … OK`), each counted once, as test where the entry names an output under `testlogs/`, as build otherwise, and as unread where bazel-remote's directory no longer holds the entry.
And it prints one line of what the job downloaded from the bucket, `setup-bazel remote-cache-s3-downloads: downloads=<n> bytes=<n> unread=<n>`: each `S3 DOWNLOAD … OK` line is one GET, counted in downloads, of an object bazel-remote then keeps byte for byte in its directory, whose size bytes sums; a download whose object the directory no longer holds is counted unread, and its bytes are not in the sum.
The size is the one the directory holds at the drain, so two cases miscount: an action cache entry that a later write of the job replaced counts at the replacement's size, and since bazel-remote logs `OK` before it reads the body, a download whose copy failed counts at the size a later fetch of that key stored.
The bucket's bill is the measure of what the cache costs; the line is each job's estimate of its share.
Like the warning, the lines hold counts alone.
`remote-cache.sh stop` stops only the recorded PID with the recorded Linux process start time: it is start's cleanup when a start fails, and the tests' entry point; no workflow step runs it.

The remote cache is the one store of the builds and test results a job reuses: setup-bazel sets no Bazel disk cache, so no job saves them in the Actions cache.
A hit the BEP marks `cachedRemotely` came from bazel-remote, which answers from its own directory before the bucket, so it is not by itself evidence that S3 served the action.
The `test-results.jsonl` execution classes distinguish execution from reuse; they do not measure S3 hits.

### How many actions Bazel runs at once

`home-rc.sh` writes `common --jobs=64` to the job's home rc, so every Bazel command of a job that runs setup-bazel reads it, whether or not it uses the remote cache.
`--jobs` bounds the actions Bazel has in flight, a remote lookup among them.
The default is `auto`, which Bazel calculates from host resources.
On the four-core runner in the example below, progress lines repeatedly showed `(4 actions, 0 running)` while remote lookups were pending.
A fresh job has an empty output base and bazel-remote directory, so reusable actions must be looked up in the bucket.
In [job 151938845001](https://github.com/cybermonklabs/legion/actions/runs/49369251668/job/151938845001), the test result was cached, but Bazel reported 1,221 remote cache hits and the step took 154.5 seconds, compared with 133.5 seconds in [a run that executed the test](https://github.com/cybermonklabs/legion/actions/runs/49366755893/job/151930248721).
Bazel's default local CPU budget is `HOST_CPUS`; its local RAM budget is `HOST_RAM*.67`.
These are scheduler estimates, not hard limits on process CPU or memory use.
Input prefetch happens before local resource acquisition, so up to 64 waiting actions can download inputs at once, outside the CPU budget.
Each blob read has a 120-second deadline, and each retryable failure counts toward the failure circuit breaker.
Bazel 8.9.0 defaults `--remote_max_connections` to 100 and `--remote_max_concurrency_per_connection` to 100 for gRPC.
Those flags limit connections and requests per connection, not the number of actions that Bazel schedules.
The cache configuration does not change either flag.
A unit's own `--local_test_jobs=1` (dispatch-memory, dispatch-two-builds) still runs its tests one at a time, but a test can run alongside up to four default-CPU build actions on a four-core runner.

A [baseline](https://github.com/cybermonklabs/legion/actions/runs/49391083819) and a [64-job comparison](https://github.com/cybermonklabs/legion/actions/runs/49395644484) used a workflow limited to three jobs, with a warm build cache; the largest of these jobs downloaded about 190 MB from the bucket.
The commits differed in the resource flags and a timestamp added to the probe's memory sampler; they were not identical trees.
The steps below still executed external tests, so their times do not show a fully cached test finishing in seconds.
The infra job's Bazel step passed in both runs, but the job failed a subsequent reporting step because the cut workflow made the planner's placement check fail.

| Bazel step | Default jobs | 64 jobs |
| --- | ---: | ---: |
| plugin-pack | 209.5 s | 108.7 s |
| listener-server-change | 240.2 s | 180.1 s |
| envoy-infra-build | 254.9 s | 214.2 s |

The baseline and comparison sampled peaks of total memory used were respectively 3,056,760 and 3,092,108 KiB for plugin-pack, 2,760,324 and 3,000,820 KiB for listener-server-change, and 14,317,924 and 14,229,732 KiB for envoy-infra-build; each runner reported at least 16,324,084 KiB total.
The envoy-infra-build comparison's peak occurred during a host-Go race build after its Bazel step ended, not during the Bazel step.
The sampler observed the job at half-second intervals, so it is not an exact peak and does not establish a bound for other jobs or for larger input downloads.

### Why the caches are at /tmp/legion-bazel

The fills run on a bare runner, and the jobs `.github/workflows/dispatch-browser.yaml#shard` and `.github/workflows/dispatch-browser.yaml#alone` restore in a `container:`, so the path must be one string that both see alike.
In a container job the runner rewrites every environment value under its work directory to the container's path before a step runs (actions/runner at commit 59540b3eb0fc, `src/Runner.Worker/Handlers/StepHost.cs`, `TranslateToContainerPath`, lines 276-282; the work directory becomes `/__w` in `src/Runner.Worker/Container/ContainerInfo.cs`, lines 54-56), and a JavaScript action gets its inputs as `INPUT_*` environment values (`src/Runner.Worker/Handlers/Handler.cs`, `AddInputsToEnvironment`, lines 175-188).
`actions/cache` hashes its `path` input, as the step gets it, into the entry's version (actions/toolkit at commit 0c3a9c332b67, `packages/cache/src/internal/cacheUtils.ts`, `getCacheVersion`, lines 136-159), and a restore takes only an entry of its own version.
So a path under `${{ runner.temp }}` hashes as `/__w/_temp/...` in those jobs and as `/home/runner/work/_temp/...` in the fill, and a fill never serves them: every shard and alone job of a run logs "Cache not found" for keys whose prefix the bare jobs of the same run restore.
`~` would not do either: the container's home is `/github/home` (`src/Runner.Worker/ContainerOperationProvider.cs`, lines 310-314), and an entry holds its paths relative to the workspace (`resolvePaths` in the same `cacheUtils.ts`, lines 48-67) and packs and unpacks them in the workspace with tar's absolute-names option (`packages/cache/src/internal/tar.ts`), so a fill's `~/x` would land at `/x` in the container.
`/tmp` is under none of the runner's mappings, so both jobs hash the same string, and the entry, which names it from the bare workspace `/home/runner/work/legion/legion` as `../../../../../tmp/legion-bazel/...`, climbs to `/` from the container's `/__w/legion/legion` too and unpacks at the same directory.
In the container it is the image's own `/tmp`, `drwxrwxrwt` in the base layer of the pinned image, which the job's `--user 1001` writes, and the image carries `zstd` (`.github/docker/browser.Dockerfile`), so the restore takes the fill's compression method, which the version hashes too (`getCompressionMethod`, lines 102-112).
Rule 14 of `.github/scripts/check-workflow-files.sh` (`.github/scripts/ci_workflow_rules.py#container_restores`) refuses a path under `${{ runner.temp }}`, `${{ github.workspace }}` or `~` of a family that a job without a `container:` saves and a job with one restores.

Room: on ubuntu-24.04, `/tmp` is on the root file system, the one that holds `runner.temp`, so the path takes no room from it.
On a run of main, envoy-smoke on ubuntu-24.04 read "/tmp, /home/runner/.cache/go-build, /home/runner/go/pkg/mod, /var/lib/docker on /: total 151263856 kB, free 77656116 kB", where `/var/lib/docker` holds a container's own `/tmp`, and tool-fallback there read `runner.temp` on the same `/` with 87,103,444 kB free.
On ubuntu-24.04-arm, tool-fallback-arm read "/home/runner/work/_temp, /home/runner/go/pkg/mod, /var/lib/docker on /: total 151263856 kB, free 110104964 kB"; no job there measures `/tmp` itself.
The three Bazel entries come to about 1.3 GB ([The cache footprint on main and the storage limit](#the-cache-footprint-on-main-and-the-storage-limit)), and a job restores one or two of them.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
What `main` holds against it:

- The families that are not Bazel's come to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`).
  The largest are `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (`ci-caches.yaml`, 1.8 to 2.9 GB each).

- Bazel's two families, the repository cache and [the repo contents cache](#the-repo-contents-cache), come to about 1.3 GB: a repository cache entry for each OS and architecture (about 280 MB each) and one repo contents entry (about 760 MB) for Linux/X64, the only platform a job restores it on; the three entries a fill of `ci-caches.yaml` saves.
  One repository cache for each job, in place of one for each OS and architecture, would add about 38 GB.
  Builds and test results are in the remote cache in S3, outside this limit.

- So `main` holds about 19.9 GB that runs read.

That leaves no steady 30.1 GB of free room:

- A push to `main` saves its new entries before the old ones go: the Go jobs save about 8.9 GB and the Bazel legs about 1.3 GB, and `refill-superseded` and `bazel-superseded` delete the entries they replace only after every job of their fill has ended.
  When the two refills overlap, the total peaks at about 30.9 GB.

- The families that save a new key on each build, with no job that deletes the old one, grow until GitHub evicts them: `buildkit-blob` (`worker-image.yaml` writes its `cache-to` on main), `codeql-trap` and `index-worker-image`.
  `buildkit-blob` grows about 5.5 GB a day, so `main`'s caches reach the limit within about 5.6 days, and stay there.

- At the limit, GitHub evicts the entries read least recently first.
  The entries that runs read every day are read most recently, so they go last, and the per-build blobs that no run reads again go first: a refill past the limit evicts those blobs, not the entries the next runs restore.

Who can raise the limit, and what it costs:

- A repository's limit cannot pass its organization's (`PUT /repos/{owner}/{repo}/actions/cache/storage-limit`, with repository Administration write).
  The organization's limit takes organization Administration write and a payment method (`PUT /organizations/{org}/actions/cache/storage-limit`), and an enterprise setting can cap it.
  No workflow or agent holds organization Administration write on `cybermonklabs`, so an organization owner makes that change.

- Each repository gets 10 GB of cache storage with its plan, and GitHub bills the storage past 10 GB at 0.07 USD per GB-month, metered on each hour's peak, whenever the limit is above 10 GB.
  So the 50 GB limit costs at most 2.80 USD a month.

## The prepush strace recorder

`prepush-strace` fills the exact recorder key restored by [the install-strace action](../actions/install-strace/action.yml).
It runs on `ubuntu-24.04`, like its consumer `daemon-go-legs`.
It runs only in main's cache scope, on a push or dispatch with `inputs.only != 'bazel'`.
A `dispatch-builds` run therefore also performs this lookup.
The job runs no test.
Its 20-minute ceiling is a first-run allowance, not a measured duration.

Both the action and the fill read the same platform and inputs hashes from `install.sh --identity`.
Their key is `prepush-strace-<os>-<arch>-<platform-hash>-<inputs-hash>`.
The inputs hash covers the action's recipe files: the source pin `source.json`, the installer `install.sh` and each patch the source pin lists (`next-event.patch`).
The platform includes `uname -s`, `uname -m`, the first GCC and libc version lines, and `ImageOS` and `ImageVersion` when set; the other notes and guides point here for it.
The platform hash uses 32 hex digits of SHA-256.
The inputs hash uses all 64.
The shorter platform field keeps the existing `cache-superseded.sh hash` mode from treating a different runner image as a replaced input hash.

The fill's `lookup-only: true` restore has no `restore-keys`.
Only an exact miss runs the shared installer and saves its complete output directory under the lookup's `cache-primary-key`.
The action also has no `restore-keys` and saves nothing on a pull request or merge group.
A miss builds from the single verified Launchpad archive, including on a cold pull request before merge.
A hit verifies the recorded inputs, platform and actual binary hash and fails on a mismatch.
Version `6.8` alone is insufficient.
Each image rollout builds from source until main fills that image's key.

`prepush-strace-superseded` runs after a successful fill in a separate job, so the build holds no cache-delete token.
It keeps the new key and deletes this ref's entries for the same OS, architecture and platform with other inputs hashes.
Other image keys remain available during an image rollout and expire under GitHub's unread-entry eviction.
The cache directory is `${{ runner.temp }}/prepush-strace` on both sides.
No consumer runs in a container.
The installer verifies the exact archive size and SHA-256 before extraction, applies only the upstream C correction with zero fuzz, and publishes a complete identity and binary through same-parent staging.
It compiles with `CFLAGS=-O2` and no `-g`: debug info would record the run's random build directory and the build-id would hash it, so each cold leg would build a binary of its own, and that binary's hash is in every `daemon-go-legs` test's key through `LEGION_RUNNER_TOOLS` ([the daemon-go notes](ci-job-daemon-go.md#why-the-push-recorder-is-built-before-bazel-setup)).
Two builds of one recipe into different directories on one platform give one SHA-256; the hosted proofs' `recorders` step checks it.
See [the recorder guide](../../docs/testing/prepush-strace-recorder.md).

The fill runs once per main push and once per non-Bazel dispatch on main.
The cleanup runs at most once per fill, only when the fill saves a missing key.
Cold: 48 s build, 49 s step (run 49158445475, job 151222215157). The warm restore and `--check` are unmeasured until `main`'s fill saves the key.
The net hosted runner bill is $0/day for these standard public-repository runners.
That does not make their runner minutes free in a gross-cost comparison.

