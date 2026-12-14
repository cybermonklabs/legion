# Notes for the cache filler's workflow

The derivations and the history behind `.github/workflows/ci-caches.yaml`, the workflow that
fills the Actions caches ci.yaml's jobs restore: what it fills and why, and the derivations behind
its budgets. A `# why:` line of that file names the section here that holds the derivation or
the record its text rests on, as `.github/ci-notes/README.md` says. Each value's own arithmetic
stays on its line in the workflow file, and the budgets of that file's other jobs are still
derived in the comments above their keys. A derivation or a history of ci-caches.yaml comes
here, and the workflow keeps a line or two beside the value or the step it is about, with a
`# why:` line that names the section. Its longer comment blocks moved here when it neared the
64,000 bytes .github/scripts/check-workflow-files.sh holds each workflow file to.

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
it shares with ci.yaml's docs job. The entries it fills that are no Go family, the bun family among
them, are in .github/ci-notes/ci-caches.md#the-entries-that-are-no-go-family.

## When the workflow runs, and why it has no paths

A push to main is what writes the default branch's cache scope; workflow_dispatch fills a family by
hand, after a Go bump, a move of the Lean toolchain or an eviction. No `paths:`: the families filled
on every push hold the build of many packages of a module and of the modules it imports, so nearly
any change to Go code is theirs, and a push that changes none of it compiles nothing on the restored
entry; the other keys hold a Go version, that toolchain file's hash, the Bun version .bun-version
pins, a release's commit beside the hash of the script that builds it or, for go-envoy-infra, the
hash of the infra workspace's module files, not a file list, so what the push touched decides
nothing for them, and a run whose keys are all there is seconds for them, but for the
dispatch-builds job's checkout of the whole history, which its key needs.

A release is tagged minutes after its push to main (release-envoy-listener.yaml builds first), so
the push's own fill resolves the release before it, and the pull requests and merge groups after the
tag ask dispatch-two-builds for the new one. So that workflow's release_publish job, once it has
tagged a release, dispatches ci-caches.yaml on main with `only: dispatch-builds`, which runs the
dispatch-builds jobs alone: every other job's `if:` leaves that run out, since a release changes
none of their keys.

A dispatch with `only: bazel` runs the Bazel fill alone: the bazel-units, bazel-repository and bazel-superseded jobs, which save only the Bazel repository cache.
It fills that cache on a branch other than main before a measured run of ci.yaml on that branch, such as a run that times the jobs Bazel selects on a scratch branch.
Such a run must restore the go-* and elan entries from main, as a merge group does, so this fill saves none of them on the branch; saved there, they would also add their gigabytes to the repository's cache total, past which GitHub evicts main's entries.
A push counts as `all`.
Each job that runs on `all` alone carries `if: (inputs.only || 'all') == 'all'`, which a push's empty input meets; the Bazel jobs carry `inputs.only != 'dispatch-builds'`, and the Dispatch build jobs `inputs.only != 'bazel'` beside their `github.ref == 'refs/heads/main'`.
envoy-infra-superseded calls no status function and needs envoy-infra, so it is skipped with it.

## One fill at a time per ref, and no cancellation

One fill at a time per ref, and no cancellation: a cancelled run saves nothing, so cutting the running fill short would leave the caches where the fill before it left them, and the next fill would compile both commits' changes.
One at a time also keeps a superseded job's deletes from meeting another fill's save.
The default queue holds the newer run until this one ends, and a push after it replaces the one waiting, since the newer commit's fill holds what the waiting one's would.
A dispatch-builds run has a group of its own, so it never replaces a waiting push fill, whose Go families it would not fill; it can run beside a push fill, and dispatch-builds-superseded deletes no main entry newer than the one it keeps, so neither run's deletes take the other's new entry.
A bazel run has a group of its own for the same reason.
It fills another branch, where no push fill runs; beside a push fill on main, bazel-superseded too deletes only the entries created before the one it keeps.

## Why the superseded jobs alone may delete entries

Reading the tree and the caches is all ci-caches.yaml does but in five jobs: the cache scope needs
no token scope of its own, and nothing in it reports a check or writes an artifact. The
refill-superseded, envoy-infra-superseded, dispatch-builds-superseded, bun-superseded and
bazel-superseded jobs alone take `actions: write`, to delete the entries a fill replaced or this
repository keeps no more, and build nothing.

## The Go families, their readers and their runners

Nine Go families, each one a restore step of ci.yaml's run names, keyed on the runner's
architecture and on the Go version the family's own module installs (go-envoy-infra on the hash
of its module files too, for the reason its job gives): go-notices (lint's notices step),
go-daemon (typecheck, text-checks, daemon-go, step-models-chain, dispatch-floor and pi-legion), go-envoy
(envoy-go-build and its readme-guard job, listener-server-change, envoy-e2e-local, envoy-session-stall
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
go-browser-binaries (the binaries job of
.github/workflows/dispatch-browser.yaml, which runs for every caller of the file and on every
lane, and whose `CGO_ENABLED=0` builds share most of their cache keys with a cgo build: net and
os/user build other files without cgo, so they and every package above them have other keys, and
on a go-envoy-test entry 427 of the 1,034 packages of the job's closure were stale;
.github/ci-notes/ci-caches.md#the-go-browser-binaries-family), go-envoy-smoke
(envoy-smoke, whose three go commands build in the root workspace: the smoke test, and
envoy-infra's host live tests and plugin; .github/ci-notes/ci-caches.md#the-envoy-smoke-family),
go-envoy-race (every leg of
envoy-go-race, envoy-go-race-api and envoy-go-race-docs, the envoy race lane),
go-envoy-darwin-vet (envoy-go-build's darwin vet, whose build cache is a directory of its own,
the GOCACHE of that step's env) and go-envoy-infra (envoy-infra-build and envoy-infra-go, and the
build job of release-envoy-infra.yaml).

A job restores a family only where its own host go reads one: a run step's go build, run, test or
vet, or a Bazel test that runs the host go outside the sandbox (setup-bazel's `export-go-env`),
such as daemon_test's builds of the Envoy binaries or a go vet target. Bazel compiles a job's own
Go tests with its own Go SDK and reads no family. Two jobs restore none. plugin-pack's tests run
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
first; daemon-go, step-models-chain, dispatch-floor, pi-legion, envoy-go-build,
the browser lane, the two-build jobs and the release builds on the second);
and go-envoy-smoke, go-envoy-darwin-vet and go-browser-binaries on ubuntu-24.04 alone, where
envoy-smoke, envoy-go-build and the binaries job run. A leg builds what that
runner's readers build and no more: go-daemon's arm64 readers are typecheck and text-checks, whose
host-go tests load the daemon module against the export data typecheck's vet compiles, so its arm64 leg
runs typecheck's vet and leaves the test and race builds to the x86_64 leg; go-envoy-test's
x86_64 leg leaves both agent-secrets' builds
(#why-the-go-envoy-test-fill-builds-agent-secrets) and the API's counted test binary
(#why-the-go-envoy-test-fill-builds-the-apis-counted-test-binary) to the arm64 leg, where
their envoy-go readers run.

go-notices carries the architecture before the OS (go-notices-<arch>-<os>-go<version>) and the
other eight after it: the go-notices entry holds go-licenses, a program lint's notices step runs,
and a run of a workflow file older than the architecture in the key restores by go-notices-<os>-,
which an <os>-<arch> key starts with (ci-job-lint.yaml's restore step says what that did). One Go
setup per leg, since the key carries the version that module's go.mod names: the daemon's go.mod
for go-daemon and for go-notices, which lint installs the daemon's Go for; the envoy module's for
go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race, go-envoy-darwin-vet and
go-browser-binaries (go-envoy-smoke builds in the infra module's workspace too, on that same Go,
as envoy-smoke does); the infra module's for go-envoy-infra.

A fill's restore asks for the readers' key, with that key and a `-` as its restore-keys. GitHub
matches the key itself as a prefix too, so an entry of another Go version is restored only when
that version's text starts with this one's (go1.27.30 for go1.27.3), and Go keys every object of
its build cache on the toolchain that compiled it, so such an entry costs only its download. No
entry carries the readers' key itself any more, so GitHub's matching gives a reader the newest
entry whose key starts with it: the last fill's.

## Why each fill builds on the newest entry of its family

Every Go family but go-envoy-infra is filled again on every push to main: the fill restores the
newest entry of its family, runs on it the build its readers run, which compiles only what changed
since that entry was saved, and saves the result under the readers' key followed by the commit
(`-${{ github.sha }}`), so a reader's prefix match finds the last fill's entry.

These keys used to name the Go version alone, and the fill saved only when that exact key was
missing, so each family was filled once per Go version. The go-daemon, go-envoy and go-envoy-test
entries every job restored on 2026-11-22 had been saved on 2026-11-18 between 13:03 and 13:08Z
(go-notices' on 2026-11-19), and at main's e7381b7d4c9 a job that restored them had to compile
again 312 of the daemon module's 335 packages and 573 of the envoy module's 618 (`go list -test
-deps -f {{.Stale}}`); from an entry filled five merges earlier, 135 and 321. The
refill-superseded job deletes the other entries of the family once the new one is listed, three a
run at most, newest first, so that its deletes are three priced ladders inside the job's budget
(#the-refill-superseded-job); a common run supersedes one,
so each family keeps one entry per runner, as it did before. A job that is downloading a deleted
entry at that moment gets a cache miss: actions/cache/restore warns and the job goes on, compiling
what the entry would have given it, so it is slower, not failed.

## Why each fill keeps only what its own build used

Each fill keeps in the build cache only what its own build used: a step before the build marks
every restored entry unused, the build marks what it reads or writes, and a step after it deletes
the rest (.github/scripts/go-cache-working-set.sh). Without that, an entry grew with each fill: a
build adds the objects of every package that changed and nothing takes the replaced ones out, since
Go's own trim deletes only what no build has used for five days and every fill was within that.
go-envoy-test grew from 690 MB on 2026-11-22 to 2,039 MB by 19:18Z on 2026-11-23, and its restore
in dispatch-browser's binaries job from 15.5 s to 59 s at the median.
The module cache keeps every module version it has downloaded, with its zip and adjacent metadata.
`end` deletes unused build objects alone and leaves the module cache as it is ([why the fills keep the module zips](#why-the-fills-keep-the-module-zips)).
Those versions can accumulate across fills.
A Go bump starts the family again: after a bump the fill finds no entry of the
new Go (unless an older version's text starts with the new one's, as the section on the Go families
says) and builds from nothing.

## What the go-daemon fill builds on each leg

go-daemon keys on packages/daemon/go.mod's Go: ci.yaml's typecheck, daemon-go,
step-models-chain, dispatch-floor and pi-legion set Go up from it. The legion release's build and
floor call restore it too. One leg per runner, because typecheck runs on ubuntu-24.04-arm and the
other four on ubuntu-24.04, and the key carries the runner's architecture. Each leg builds what its
runner's readers build: typecheck's vet on both, and the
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
the packages of the `daemon-go/race` unit (internal/intake, internal/launcher,
internal/sessionproxy and internal/shimwire) and of the
`daemon-go/race-daemon` unit (internal/daemon). Those units are Bazel runs under `--config=race`,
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
daemon-go, step-models-chain, dispatch-floor and pi-legion run on ubuntu-24.04; their tests are
Bazel runs, and the host go they run (the Bazel tests that call it through setup-bazel's
`export-go-env`, and Stage 1's `go build ./cmd/legion`) reads these objects.
The fill links no e2e-tagged test binary.
The floor's e2e-tagged driver still uses the entry's module cache and the imported packages' objects, because the module's e2e tag is on test files alone.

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
envoy-session-stall's test/envoy-stack.ts build, and whose packages listener-server-change compiles
too: the listener, the in-process NATS server's natsd and fixturebuckets, which provisions that
server with the buckets a listener copies. An -o ending in a separator names a directory, as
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

The envoy job's time limit, from its measured runs and its retried module download, is derived in
.github/ci-notes/ci-caches.md#the-envoy-and-envoy-test-jobs-budgets.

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
connection sizing program each of those jobs' pg-connection-ceiling.sh step runs
(`go run ./internal/dispatch/store/cmd/connections`). The envoy-race job fills it on
ubuntu-24.04-arm, the runner of all three jobs, on every push to main, as the other families are
filled; every leg of the three jobs restores it.

`envoy-go-race-docs` keeps its native `go test -race` run and reads this entry's race objects and modules.
The other race lanes use Bazel under `--config=race`, whose objects Bazel's caches hold.
Every leg's native sizing step also reads the sizing program's objects and modules.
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
module cache on disk, 327 MB and, without the module zips, 129 MB compressed (probe run
45779631560, job 139771656168): about 0.46 GB saved, one entry, kept alone by
refill-superseded. That probe ran #5662's fill, which deleted the zips; the fill keeps them now
(#why-the-fills-keep-the-module-zips), so the entry is larger by their compressed size, which
that probe did not measure.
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

The fill is go-envoy-test's: it restores the newest entry, downloads both workspaces' modules
through the retry (.github/ci-notes/ci-caches.md#the-go-module-downloads-before-each-fills-builds),
marks the entry unused, builds and starts the two test binaries as the job's go test does
(`-run '^$'`, so no image or Docker is needed) and builds the plugin, deletes the build cache's
entries those builds did not use, keeping its module zips
(.github/ci-notes/ci-caches.md#why-the-fills-keep-the-module-zips), and saves under the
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

The warm 2.9 and 2.7 min per leg and cold 4.5 and 4.2 min before an 8 s save that [the envoy-test job's budget](#the-envoy-and-envoy-test-jobs-budgets) cites predate the arm64 counted build.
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
The `stores` assignment is a line of its own, so that under `bash -e` a failed read fails the step.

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

## Why the fills keep the module zips

Every Go cache fill that saves `~/go/pkg/mod` (`go-daemon`, `go-notices`, `go-envoy`,
`go-envoy-test`, `go-envoy-race`, `go-envoy-smoke`, `go-browser-binaries`, and `go-envoy-infra`)
retains `~/go/pkg/mod/cache/download/**/*.zip`. Both the fills and the jobs that restore those
entries run a retried `go mod download` step before their host-Go builds so no module fetch happens
unretried inside a build or test step.

Go 1.27.3's `DownloadModule` calls `DownloadZip`, which requires both the `.zip` and its
`.ziphash` for a cache hit. In a single-module control on Go 1.27.3, `GOPROXY=off go mod download`
succeeds with the zip present; after the zip is deleted, `GOPROXY=off go build ./...` still
succeeds from the extracted tree, while `go mod download` fails until the proxy serves the zip
again. Keeping the zips avoids re-fetching them from the module proxy on every reader's
`go mod download` step.

`.github/scripts/go-cache-working-set.sh` therefore trims `GOCACHE` alone and leaves `~/go/pkg/mod`
and its zips intact. Measured zip footprints across the fills:

- `go-envoy-test`: 272 MB (160 files) on arm64 and 210 MB (150 files) on x64 (runs 45722872667 and
  45722872215; saved entries 939 vs 708 MB on arm64 and 859 vs 690 MB on x64, with `envoy-go`
  restore 20 vs 16 s, though those runs also differed by about 330 build-cache entries).
- `go-daemon`: 202 files (275 MB) per runner; `go-notices`: 306 files (485 MB) on arm64;
  `go-envoy`: 32 files (65 MB) on x64 and 39 files (77 MB) on arm64; `go-envoy-infra`: 202 files
  (310 MB) per runner (measured in run 45743937976, when the go-envoy entry held only the
  listener's and natsd's modules, before the x64 fill also extracted the darwin vet's module
  sources).
- `go-envoy-darwin-vet` saves only its darwin `GOCACHE` directory and holds no module cache.
- `envoy-go-race`'s forced-order steps read `nats-server`'s tree through `go list -m -json`
  (`packages/envoy/scripts/forced-order.sh`), which fetches nothing, and keep `go mod download` for
  any version no cache holds.

## Why a lookup's save takes the lookup's key

go-envoy-infra, elan and the historical Dispatch builds are looked up first (`lookup-only`, and no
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
job restores, keyed on the model's Lean toolchain pin (.github/ci-notes/ci-caches.md#the-elan-home),
the bun family (`~/.bun/bin`), which `.github/actions/setup-bun` restores and the `bun` job saves on
a push to main (`bun-superseded` deletes older versions,
.github/ci-notes/ci-caches.md#what-bun-superseded-deletes), and the two earlier Dispatch builds
dispatch-two-builds restores, each keyed on a release commit and the build script's hash
(.github/ci-notes/ci-caches.md#the-two-dispatch-builds).
The Bazel repository cache is described in #the-bazel-caches.
The `changes` job restores the shared Bazel repository cache and starts no remote cache: its setup-bazel call passes no cache input.

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: dispatch-browser.yaml's
shard and alone jobs run in the image this repository builds, which carries both, and
check-workflow-files.sh rule 14 refuses a save whose restore no job makes.

## The Go module downloads before each fill's builds

Each Go fill downloads the modules its builds compile once, retried, before those builds (the
Retries note of .github/ci-budgets.md; the retried unit is the download, never the build and
never the test). On every run, as the builds run on every push now: the restored entry's module
cache holds what the last fill downloaded, so the call fetches only what moved since.

- The daemon job makes one call: the root go.work binds packages/daemon and packages/envoy, so a
  download in packages/daemon reads the root workspace's requirements.
- The notices job makes three calls, one for each workspace the notices script builds in: the root
  go.work (packages/daemon), packages/envoy's own go.work and packages/envoy/infra's own go.work.
  packages/daemon is downloaded there though the daemon job downloads it too: the two jobs answer
  different keys on runners of their own, so neither can lean on the other's module cache.
- The envoy job makes one call for its build, and the envoy-test job, a job of its own, one for
  its builds, each after its job's restore, which would otherwise unpack over what the call
  wrote. The envoy job's x64 leg also warms the paired architecture-check and spec-check build,
  whose `GOWORK=off` module versions that call does not fetch, so
  `.github/scripts/build-envoy-command.sh` fetches them itself, retried, before it builds.
- The envoy-race job makes one call for its race build and the sizing program, after its restore
  for the same reason.
- The envoy-smoke job makes two calls, one for each workspace its three builds compile in:
  packages/envoy's own go.work for the smoke test, and packages/envoy/infra's own go.work for the
  host live tests and the plugin. Both run after its restore, for the same reason.
- The darwin vet's call runs on top of the module cache go-envoy's newest entry gave. `go mod
  download` with no arguments takes the whole build list, every platform's modules among them, so
  the darwin vet finds its own.
- The browser-binaries job makes one call for its two builds and the connections program, after
  its restore for the same reason.
- The envoy-infra job's one call runs on that build's own condition, so a run that finds the key
  downloads nothing: packages/envoy/infra's go.work binds it and packages/envoy, and a download in
  it reads both modules' requirements. Its lookup is `lookup-only`, so no module cache is ever
  restored there and the cold figure below is what a miss pays.

180 s per attempt, for every one of them: the slowest cold `go mod download` measured is 113 s,
for packages/envoy/infra, against 81 s for packages/daemon and 77 s for packages/envoy, each on an
empty module cache on 2026-11-07, so the bound is 1.6 times the slowest of the three. It can be
that tight where a tarball fetch's could not: an attempt the bound kills leaves what it fetched in
the module cache for the next one to resume from. A run with no entry of its Go to restore, as
after a Go bump, starts from an empty module cache, and that cold figure is what it pays.

Each of those steps carries its own retry arithmetic, so an exhausted download fails the step by
name rather than being cut part way by the job: one call, 5 x (180 + 5) + 150 = 1075 s -> 18 min; two
calls, 2 x (5 x (180 + 5) + 150) = 2150 s -> 36 min; and three calls,
3 x (5 x (180 + 5) + 150) = 3225 s -> 54 min.

## The go-browser-binaries family

What dispatch-browser.yaml's binaries job compiles, and nothing else: the two `CGO_ENABLED=0`
builds (five binaries, natsd, the bus of the alone job's `chromium-bus` leg, among them) of its
"Build the binaries the browser suite runs" step and the `go run` of its connections step. The
job runs for every caller of that file - ci.yaml's dispatch-browser and
dispatch-browser-pr jobs and dispatch-browser-nightly.yaml - and on
every lane. Each of the fill's two steps runs the text of the job's step whose name it starts
with, in its directory, so the entry holds each object under the key that job asks for:
`.github/scripts/ci_workflow_rules.py#BINARIES_FILLS` gives the two texts, and rule 17 of
check-workflow-files.sh fails the check when a step of either side runs another text, in another
directory or under an env or an earlier step that can move what go compiles, when the two jobs set
Go up from another go-version-file, go-version, go-download-base-url or architecture, which the
readers' restore-keys do not carry (they carry `runner.arch`, not the architecture of the Go
setup-go installs, whose default GOARCH changes the key of every object), and when the job runs a go
command in a step no pair names. So a change to the job's step changes the table and the fill with
it.

The job restored go-envoy-test before, whose objects are compiled with cgo on. With
`CGO_ENABLED=0`, net and os/user build other files, so every package above them has other cache
keys: on a go-envoy-test entry, 427 of the 1,034 packages of the job's closure were stale (`go
list -deps -f {{.Stale}}`), against 4 with cgo on. In one 4-CPU build-cluster pod (main
1cd586b462b, three runs each), the job's builds took 94-103 s on no build cache, 77-80 s on
go-envoy-test (423 compiles) and 7.5 s on this family's entry (0 compiles). On CI the build step
took 64-108 s on go-envoy-test over 22 binaries jobs of 2026-11-27, and the job's restore 12-27 s
of a 721 MB entry.

The family starts with no module cache. The fill's download step fetches the whole build list of
packages/envoy's workspace before the builds (#the-go-module-downloads-before-each-fills-builds),
as the binaries job's own download step does, and the fill keeps the zips, as every fill does
(#why-the-fills-keep-the-module-zips). A fill from nothing on main, run 45468247148, which
downloaded only the 106 modules the builds read and kept their zips, saved 523,275,050 B. An entry
of this fill also holds the modules of that build list that the builds do not read, and
no run has measured its size yet. It runs on ubuntu-24.04 alone, the runner the binaries job runs
on; from nothing the job took 138 s in that run, its builds 98 s of it.

## The refill-superseded job

It deletes the entries of go-daemon, go-notices, go-envoy, go-envoy-test, go-envoy-smoke,
go-envoy-race, go-envoy-darwin-vet, go-browser-binaries and lint's two Bazel caches that the fills
replaced, once each fill has saved its new one. Each fill saves a new entry, over a gigabyte for
most families, so without this the entries would pile up: GitHub drops an entry only after seven
days unread, and over the repository's cache limit it evicts the least recently used entries,
which can be another family's live one. For each family and architecture it keeps one entry of
this ref, the one the fill just saved, and deletes the others of that family and runner and, for
a Go family, Go version, three a run at most (below): those whose key is the readers' key followed
by `-`, and the one under the readers' key itself, which the fills saved before they named the
commit and which would otherwise win every reader's restore as an exact match. The family then
holds what it held before the refill, one entry per runner, in a repository near its cache
limit. A job that is downloading a deleted entry at that moment gets a cache miss:
actions/cache/restore warns and the job goes on, compiling what the entry would have given it,
slower but not failed. An entry of another runner or, for a Go family, another Go version is no
such entry and stays. None is deleted unless the new key is among this ref's entries, so a save
that did not land leaves the old entries in place. It is a job of its own, so the token that may
delete caches is in no job that builds code. Its legs, and those of envoy-infra-superseded,
dispatch-builds-superseded, bun-superseded and codeql.yaml's gomod-superseded, run
.github/scripts/cache-superseded.sh, which took the three step bodies out of
ci-caches.yaml when that file came near its 64,000 bytes (a file at that size moves its bodies to
.github/scripts, main's #5649). A cache key is text any build that saves on this ref chose, so the
script never splits or prints one raw: the list stays JSON, jq selects the numeric ids to delete,
and each id is checked to be a number before `gh cache delete` gets it. One leg per family and
architecture, each keeping the key that fill's leg saved, under the output name the fill gives it;
a leg whose fill saved nothing (it failed before its save) skips its steps, and the job runs when
any fill failed, so one failed fill does not stop the others' deletes. Every leg runs on
ubuntu-24.04-arm: gh and jq need nothing of an x64 machine.

Each read and each delete retries through `.github/scripts/ci-retry.sh` at 30 s an attempt, the
bound this repository gives a `gh` read of the API (dispatch://INFRA-1545, R1), run through
gh-read.sh's gh_wait_reset: the list is one ladder, 5 x (30 + 5) + 150 = 325 s, and each delete one
more. A leg deletes three entries at most, newest first, in the script's loop over three literal
passes, the same loop in each of its modes: a common run deletes one, the entry the fill
before it saved, and the first run after the keys took the commit deletes the entry under the
readers' key beside it; a third is room for one a failed run left. Any more stay, a warning says
how many, and the next fill deletes them, since each fill adds one entry and may delete three. A
delete whose first attempt landed and whose answer was lost is refused
on its retry as an entry that is gone, and fails the step by name; the next fill deletes what is
left. The step's own retry arithmetic is 325 + 3 x 325 = 1300 s -> 22 min; `refill-superseded`
keeps `main`'s 5-minute limit (`.github/ci-budgets.md#the-budgets-note`), so the step is cut to
4 minutes, the most that fits inside 5 minutes less the job's other measured work.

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

It deletes the go-envoy-infra entries the envoy-infra fill superseded, once it has saved the new
one. A module-file change gives the family a new key, and the entry under the old key, about
1.4 GB, is then read by no run of this ref: left alone it would hold its space until GitHub drops
it after seven days unread, and over the repository's cache limit GitHub evicts the least
recently used entries, which can be another family's live one. An entry the new one supersedes
is one of this ref whose key is the new key but for its 64-hex module-file hash: the same
family, runner and Go, with older module files, the hashless key of the fill before this one
included. An entry of another runner or another Go is no such entry and stays, so a fill that
runs once per architecture deletes nothing the other leg saved. None is deleted unless the new
key is among this ref's entries, so a save that did not land leaves the old entry in place. A
job of its own, so the token that may delete caches is in no job that builds code. Its step runs
the hash mode of .github/scripts/cache-superseded.sh (#the-refill-superseded-job). A cache key
is text any build that saves on this ref chose, so the script never splits or prints one raw: the
list stays JSON, jq selects the numeric ids of the superseded entries, and each id is checked to
be a number before `gh cache delete` gets it. A key holding a newline then cannot add a line of
its own, such as `--all`, to that list. One leg per architecture of the fill, each keeping the
key that architecture's leg saved, under the output names the envoy-infra job gives it; a leg
whose architecture filled nothing skips its step. Both legs run on ubuntu-24.04-arm: gh and jq
need nothing of an x64 machine.

Each read and each delete retries through `.github/scripts/ci-retry.sh` at 30 s an attempt, the
bound this repository gives a `gh` read of the API (dispatch://INFRA-1545, R1): the list is one
ladder, 5 x (30 + 5) + 150 = 325 s, and each delete one more. A fill supersedes the one entry the fill
before it saved, so a common run deletes one, and the script deletes three at most, in the one
loop over three literal passes its every mode shares, giving retry arithmetic of
325 + 3 x 325 = 1300 s -> 22 min. `envoy-infra-superseded` keeps `main`'s 5-minute limit
(`.github/ci-budgets.md#the-budgets-note`); with no measured run in the sample, it is reported as
unmeasured and its step takes 5 minutes. Any more stay, a warning says how many, and the next fill
deletes them. A delete whose
first attempt landed and whose answer was lost is refused on its retry as an entry that is gone,
and fails the step by name; the next fill deletes nothing more.

## The two Dispatch builds

ci-caches.yaml's dispatch-builds job fills the two builds ci.yaml's dispatch-two-builds job runs the
tree against (.github/workflows/ci-job-dispatch-two-builds.yaml), each made by
packages/envoy/scripts/build-dispatch-build.sh from a commit of this repository: the previous
build, the newest legion-envoy-v* release in main's history, and the first-rollout build, the
release that job pins by its commit (FIRST_ROLLOUT_COMMIT). That job restores each, builds it on
a miss, and saves neither, since an entry a pull request or a merge group saves lands in a scope
no other run reads (dispatch://INFRA-1545, R4): the dispatch-builds job fills both in main's scope,
which every pull request and merge group reads. dispatch-two-builds saved them itself before: on
2026-11-23 25 such entries held 12.2 GB of the repository's cache and main held none, and on
2026-11-22 308 of 351 successful dispatch-two-builds jobs built the previous release again (107 s
at the median, 11 s to restore it).

Each key is the text of dispatch-two-builds' restore, which `.github/scripts/check-workflow-files.sh`
(rule 14, `.github/scripts/ci_workflow_rules.py#check_cache_round_trip`) holds the
dispatch-builds job's save to, from the same steps: the previous build's commit from
build-dispatch-build.sh, and the first-rollout commit from dispatch-two-builds' own env, its one
pin in CI, read by the dispatch-builds job with yq rather than copied. Each is looked up first, so
a run after which neither the newest release nor the script changed builds nothing and sets
neither Go nor Bun up. The job runs on each push to main and again once
release-envoy-listener.yaml has tagged a release (the `only` input,
.github/ci-notes/ci-caches.md#when-the-workflow-runs-and-why-it-has-no-paths), so the release that
pull requests and merge groups resolve after the tag is filled within minutes of it. Main alone: a
dispatched run on another branch would save the builds in that branch's scope, which only that
branch's runs read. On ubuntu-24.04, the runner dispatch-two-builds runs on: the key names the
runner's architecture, and each build's server is a binary of it. The whole history and the tags,
as dispatch-two-builds checks them out: the script resolves the previous release from the tags in
the history of origin/main, and refuses a commit older than its floor release, which it reads by
its tag.

The job resolves the previous build's commit with the same step as dispatch-two-builds, so its key names the commit that job restores.
It reads the first-rollout, base and keyed-write rollback commits from dispatch-two-builds' pins; that job's resolve step also checks that the first-rollout release's tag names its pin.
The keyed-write rollback build uses the previous-build cache family and path, because the cache version includes the path, so the restore and save keys match dispatch-two-builds' rollback restore.
After a miss saves it, the job moves that directory aside so the previous build's own build starts from an empty path.
When the previous release is the rollback pin, the two keys are one, so the job builds and saves that commit once, as the previous build.
One release build on a miss took 107 s at the median and 118 s at the 90th percentile in dispatch-two-builds on 2026-11-22, and the base release took 84 s in job 149133679547 of run 48539021097.
At most five builds miss in one run, the fixed floor's included.

## The fixed Dispatch floor

The same fill keeps the daemon's Dispatch floor from `.github/dispatch-floor.yaml`.
Its `tag` must resolve to its `commit`; the fill refuses a moved tag.
The key is `dispatch-floor-build-<OS>-<arch>-<builder SHA-256>-<floor commit>`, where the builder is `packages/envoy/scripts/build-dispatch-build.sh`.
The `dispatch-floor` job in `ci-job-plugin-pack.yaml`, called by CI and the legion release with `job: dispatch-floor`, restores the entry into `$RUNNER_TEMP/dispatch-floor`, passes it as `DELIVERY_RANK_BASE_DISPATCH_BUILD`, and saves nothing.
The entry's `COMMIT` and `envoy-dispatch` are the delivery-rank fixture's historical-build interface.
The floor has its own cache family so advancing the previous release cannot delete it.

## What dispatch-builds-superseded deletes

The job removes cache entries of a Dispatch build only after the kept key is present on main.
The kept key identifies the build, runner OS, architecture, script hash and build commit.
Entries of that build, OS and architecture on other refs are eligible for deletion, whatever their age.
The script reads main's current commit first.
A failed or invalid read keeps every entry.
A stale fill can prune other refs but cannot prune main.

When main still points at this fill's `SHA`, main entries created before the kept entry are eligible only when their build commit is the kept commit or its ancestor, or their key has no readable build commit.
A later or diverged build commit stays.
An unreadable commit comparison keeps that entry.
The creation order still comes from GitHub's newest-first list, but creation order alone cannot remove a newer release that another run built at the same head.
The implementation is `.github/scripts/cache-superseded.sh#build`.
It keeps the list as JSON and validates each numeric id before passing it to `gh cache delete`.

A leg deletes three entries at most, newest first, through three literal passes (#the-refill-superseded-job).
The list, current-main read, commit comparisons and deletes each use `retry_fetch` at 30 s per attempt.
One ladder costs at most `5 x (30 + 5) + 150 = 325 s`.
The list holds at most 1000 entries, including the kept entry, so at most 999 entries need a comparison.
The upper bound is one list, one main-head read, 999 comparisons and three deletes: `1004 x 325 = 326300 s`, excluding rate-limit waits, or 5439 minutes rounded up.
The configured ladders can therefore exceed the step limit. `dispatch-builds-superseded` keeps its 5-minute job limit, and the step remains cut to 4 minutes (`.github/ci-budgets.md#the-budgets-note`).
Entries beyond the three deletions remain for later runs, with a warning that gives their count.
A delete whose request succeeded but whose response was lost is refused on retry as an absent entry and fails the step.
The next run handles what remains.

The `floor` leg applies this rule only to the `dispatch-floor-build-<OS>-<arch>-` prefix.
It retains the current floor entry and newer main entries while deleting superseded script builds and other refs' entries of that family.
It never shares the previous-release leg's prefix, so the fixed floor stays cached when the newest release moves.

## What bun-superseded deletes

It deletes the bun entries a raise of .bun-version superseded, once the bun job has saved or
restored the pinned version's. The bun key is the runner's OS and architecture, the build variant
and the version (.github/actions/setup-bun's bun-pin and bun-cache steps), and an entry is written
once and never replaced, so a raise gives each architecture a new key and leaves a whole Bun binary
under the old one. No run of a tree that pins the new version reads it, since the restore has no
restore-keys; left alone it would hold its space until GitHub drops it after seven days unread, and
over the repository's cache limit GitHub evicts the least recently used entries, which can be
another family's live one. A pull request whose tree still pins the older version restores that
entry until it is gone, and downloads the release asset after: slower, not failed.

The bun job's outputs name the key each leg looked up under that leg's architecture, bun-x64 and
bun-arm64, as the Go fills' outputs do. The key comes from the `key` output of
.github/actions/setup-bun, the key its bun-cache step looked up and its save writes, so it is
worked out in that action alone. One leg of bun-superseded per architecture keeps that key and
runs the version mode of .github/scripts/cache-superseded.sh (#the-refill-superseded-job): it
deletes this ref's entries whose key is the kept key's prefix up to its version (bun, the OS, the
architecture and the variant) followed by a dotted version, other than the kept key, whatever
their age. The kept key is the pinned version's whether the leg's restore hit or its save wrote
it, so a run after the raise deletes the old entries either way. A kept key of another shape fails
the step and deletes nothing. None is deleted unless the kept key is among this ref's entries, so
a leg whose restore missed and whose save did not land (a dispatched run saves nothing) leaves the
old entries in place, and a leg whose bun job failed before it named its key skips its steps. The
safety of envoy-infra-superseded, for the same reasons: a job of its own, the list kept as JSON, jq
selecting numeric ids, each id checked to be a number before `gh cache delete` gets it.

The architecture and the variant are kept apart because each leg names one key, its own: an
arm64 Bun runs on no x64 runner, and an x64 runner restores the baseline build where it has no
avx2 and the other build where it does. A leg deletes its own architecture's old entries only once
its own new key is listed, so an arm64 leg that failed leaves arm64's old entry for the next run,
as refill-superseded leaves a family's. The x64 leg fills the variant of the runner it lands on
and deletes that variant's old entries alone, since R4 of dispatch://INFRA-1545 sets the scope:
"the job that saves an entry deletes the entries of its architecture and variant that an older
version left". The other variant's old entries stay until an x64 leg lands on a runner of that
variant, or GitHub drops them.

oven-sh/setup-bun's own cache, which this repository's jobs wrote before they passed that action
`no-cache: true` on every ref, is keyed bun- and the base64 SHA-1 of the release asset's URL (its
getCacheKey). Such a key names no OS, architecture, variant or version to read a prefix off, so the
version mode neither lists nor selects it, and refuses it as a kept key; no job reads those entries
any more, so they are left to GitHub's eviction, seven days after they were last read.

A leg deletes three entries at most, in the script's loop over three literal passes, as
refill-superseded does and for its reason (#the-refill-superseded-job): a raise supersedes one
entry per architecture and variant, the one the version before it left. Any more stay, a warning
says how many, and the next run deletes them. The step's own retry arithmetic is
325 + 3 x 325 = 1300 s -> 22 min; `bun-superseded`, a new job, takes 26 minutes (under the 45 a
new job takes at most; `.github/ci-budgets.md#the-budgets-note`), so the step keeps 22 minutes.

## The elan home

Two restores read the elan home: the Lean legs of ci-job-formal-models.yaml, which ci.yaml's
formal-models calls, and ci-results.yaml's job formal-models, where a program check names a Lean
model. Both restore the same elan home today. The airlock's `lean-toolchain` names the only Lean
toolchain, so both restores and ci-caches.yaml's elan job hash that file. If a second model needs
another Lean toolchain, add its key to both restores and to the elan job.
The key includes the runner's architecture because elan and the toolchain are its binaries.
The elan job runs no setup-go and fills no Go family. install-elan puts elan under $RUNNER_TEMP/elan and
the job's retried toolchain step downloads the named toolchain into it on a miss, which is the whole
of what is saved (.github/ci-notes/ci-caches.md#the-elan-jobs-budget).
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

## The envoy and envoy-test jobs' budgets

`envoy` and `envoy-test` run in separate jobs with limits derived from cold and warm measurements.
The `envoy` job took 37 s per leg warm (jobs 138290290861 and 138290290676) and 61 s / 48 s cold
before a ~0.5 GB save (run 45375660275, jobs 138381154486 and 138381153841), giving a 10-minute
limit (about nine times cold). The `envoy-test` job took 2.9 and 2.7 min warm including the save,
and 4.5 and 4.2 min cold before an 8 s save in run 45722872215 (a run without module zips; see
[why the fills keep them](#why-the-fills-keep-the-module-zips)), giving a 30-minute limit (about
six times that cold job). Those runs came before the arm64 leg built the API's counted test
binary ([why it does](#why-the-go-envoy-test-fill-builds-the-apis-counted-test-binary)).
Each job's Go module download has retry arithmetic of 5 x (180 + 5) + 150 = 1075 s -> 18 min
(`#the-go-module-downloads-before-each-fills-builds`): it is cut to 8 minutes inside `envoy` and
keeps 18 minutes inside `envoy-test` (`.github/ci-budgets.md#the-budgets-note`).
The x64 leg's paired architecture-check and spec-check build makes one retried call inside
`.github/scripts/build-envoy-command.sh`, 1075 s, beside the 13 s and 47 s the two commands'
fetches and builds took apart
(.github/ci-notes/ci-job-envoy-go-checks.md#the-two-composite-actions-that-check-the-notes-and-the-spec-files):
1135 s -> 19 min, cut to 8 minutes inside `envoy` by the same 83 s of other work (run 47437117542),
as no run has measured the step yet.
The `envoy` measurements are of the listener and natsd build alone. The x64 leg's darwin listing
step has no measured hosted time and no step limit of its own. A builds Job,
infra8482-k4-cache-proof-rskhn, estimated that leg cold at 167.4 s against the 10-minute limit:
135.4 s measured, plus 32 s for the hosted setup and save.

## The elan job's budget

`elan` keeps `main`'s 30-minute limit (`.github/ci-budgets.md#the-budgets-note`): one toolchain
download and one build of the model on a miss, where a run that finds the key costs the checkout
alone. Both `install-elan` (1708 s -> 29 min) and the Lean toolchain step (below) fit inside
30 minutes less the job's other measured work (23 s).

The Lean toolchain step is the one ci-job-formal-models.yaml's Lean legs run, run here on the same
miss that runs the build: `elan toolchain install` of the toolchain lean-toolchain names, through
`.github/scripts/ci-retry.sh` at 120 s an attempt, so the build after it downloads nothing and the
entry saved holds the toolchain formal-models reads.
.github/ci-notes/ci-job-formal-models.md#the-lean-toolchain-step-and-its-bound derives that
bound from four measured installs, this job's own among them: job 134958116292 of run 44348716140,
the first fill on ubuntu-24.04-arm, where elan's download took 4.8 s and the whole install 11.6 s.
5 x (120 + 5) + 150 = 775 s -> 13 min.

## The bun job's budget

The bun job fills the bun family, ~/.bun/bin, which .github/actions/setup-bun restores in every
job that calls it, keyed on the runner's OS and architecture, the build variant and the version
.bun-version pins. This is the family's one saving job: the action saves only where its caller
passes `save: 'true'` and the run is a push to main, and no other caller passes it, as each Go
family has one saving job.

The key names the runner's architecture, so each architecture needs an entry and a saving job of
its own: a Bun binary runs on one architecture, and an entry an x64 leg saved is one no arm64 job
restores. So one leg per runner the action's callers run on, ubuntu-24.04 (x64) and
ubuntu-24.04-arm (arm64). The action's own restore is the lookup: a leg whose key is there
restores the entry, finds the pinned Bun in it and saves nothing, so a run that finds both keys
costs a checkout and a restore on each leg.

A new job that runs on a push to `main`, it takes 45 minutes, the most such a job takes (R7 of
`dispatch://INFRA-4858/spec`; `.github/ci-budgets.md#the-budgets-note`).
With no measured run in the sample, it is reported as unmeasured; `setup-bun`'s own arithmetic is
2 x 1708 = 3416 s -> 57 min, so the step takes the job's 45-minute room.

## The dispatch-builds job's budget

The job builds, on a miss of its key, each of the four builds ci.yaml's dispatch-two-builds job
restores (the previous build, the keyed-write rollback build, the first-rollout build and the base
release) and the daemon's fixed Dispatch floor (#the-fixed-dispatch-floor), with the script and the
bounds that job's build steps run
(.github/ci-notes/ci-job-dispatch-two-builds.md#the-build-steps-budgets): each build step's own
retry arithmetic is 1075 + 1075 + 116 = 2266 s -> 38 min.

`dispatch-builds` keeps `main`'s 30-minute limit (`.github/ci-budgets.md#the-budgets-note`),
holding five cold builds on a miss: one release's build took 107 s at the median and 118 s at the
90th percentile in dispatch-two-builds (2026-11-22), and the base release's 84 s (job 149133679547
of run 48539021097), about 560 s for all five, which no run has measured. Each retried step
(`setup-bun` at 57 min arithmetic, the five builds at 38 min) is cut to the most that fits inside
30 minutes less the job's other measured work, read from job 145405017395 of run 47437117542
(406 s): that run built the previous build (170 s), found the first-rollout build's key and had no
step for the base release, the rollback build or the floor, so the whole 406 s is the other work
of the rollback, first-rollout, base and floor builds, each cut to 23 minutes.

## The daemon job's budget

`daemon` keeps `main`'s 90-minute limit (`.github/ci-budgets.md#the-budgets-note`), and its Go
module download (`5 x (180 + 5) + 150 = 1075 s -> 18 min`) fits inside 90 minutes less the job's other
measured work.

## The notices job's budget

`notices` keeps `main`'s 90-minute limit (`.github/ci-budgets.md#the-budgets-note`), which holds
the cold notices build across three modules. Both its Go module download (`3225 s -> 54 min`) and
its notices step (`5074 s -> 85 min`, `#the-notices-step-whose-script-the-gate-does-not-read`) fit
inside 90 minutes less the job's other measured work.

## The envoy-smoke job's budget

`envoy-smoke` keeps `main`'s 30-minute limit (`.github/ci-budgets.md#the-budgets-note`, about
seven times its cold run of 232 s builds and 13 s save in run 45998597537). Its two-call Go
module download (`2150 s -> 36 min`) is cut to 28 minutes inside 30 minutes less the job's other
measured work.

## The envoy-race job's budget

`envoy-race` keeps `main`'s 20-minute limit (`.github/ci-budgets.md#the-budgets-note`, against a
cold run of 143 s build, 7 s modules, and 15 s sizing in run 45779631560). Its Go module download
(`1075 s -> 18 min`) is cut to 17 minutes inside 20 minutes less the job's other measured work.

## The envoy-darwin-vet job's budget

`envoy-darwin-vet` keeps `main`'s 30-minute limit (`.github/ci-budgets.md#the-budgets-note`,
against a cold vet of 803 s on a devbox and 172 s median in CI). Its Go module download
(`1075 s -> 18 min`) fits inside 30 minutes less the job's other measured work.

## The browser-binaries job's budget

`browser-binaries` keeps `main`'s 20-minute limit (`.github/ci-budgets.md#the-budgets-note`, about
eight times its cold run of 138 s in run 45468247148, job 138708870226). Its Go module download
(`1075 s -> 18 min`) fits inside 20 minutes less the job's other measured work.
<a id="the-notices-step-whose-script-the-gate-does-not-read"></a>

## The notices step and the go-licenses install its script retries

`Write every Go release archive's third-party notices and cross-build the commands`, in the notices
job, runs `.github/scripts/go-release-notices.sh`, the script ci.yaml's lint job runs, and so waits
for the one go-licenses install of `scripts/go-third-party-notices.sh` that
.github/ci-notes/ci-job-lint.md#the-notices-step-whose-script-the-gate-does-not-read derives,
1075 s. Beside it is the step's
measured duration from a cold cache, which holds the cold build of every release target: 674 s at
most over the 2 runs of the step in the 100 successful runs of this workflow created from
2026-11-19T12:04Z to 2026-11-21T09:04Z (job 136376790855 of run 44762031448; every other run then
found the key and skipped it). Since main's #5141 the step runs on every push, on the family's
newest entry, where it compiles only what changed since that fill, so the cold figure is the most
a run of it takes.

The script also runs `.github/scripts/release-push.sh legion-targets` (main's #5206) for the list
of legion targets its first loop builds, so the step carries that script's whole arithmetic, as
.github/ci-budgets.md#the-budgets-note prices a step whose `run:` reaches a script: charge a
fetch for each of `leak_guard`'s seven syntactic call sites, 7 x (5 x (60 + 5) + 150) = 3325 s,
as every other step that runs release-push.sh carries it
(.github/ci-notes/release.md#the-release-jobs-budgets). This is a budget charge, not seven observed fetches.
674 + 1075 + 3325 = 5074 s -> 85 min, which fits inside the job's 90-minute limit less its other
297 s of measured work (run 47451658029): floor((5400 - 297) / 60) = 85 minutes.

## The Bazel caches

Every job of ci.yaml that runs Bazel sets it up through `.github/actions/setup-bazel`, which configures a repository cache (`--repository_cache`) at `/tmp/legion-bazel/repository-cache` and restores it from the Actions cache.
[Why the caches are at /tmp/legion-bazel](#why-the-caches-are-at-tmplegion-bazel), at the end of this section, says why that path and not one under `runner.temp`.
`.github/workflows/ci-caches.yaml` fills it on every push to main (and on a workflow_dispatch with `only: all` or `only: bazel`) in three jobs: `bazel-units`, `bazel-repository` and `bazel-superseded`.

No job sets, restores or saves a Bazel disk cache.
The remote cache in S3 ([The remote cache](#the-remote-cache)) holds the builds and test results a job reuses, for main, merge groups and pull requests alike, so no job of ci.yaml saves a Bazel entry in the Actions cache.
Rule 14's `check_no_bazel_disk_cache`, which `check_cache_round_trip` calls, refuses an `actions/cache` step of any workflow or local action that names a Bazel disk cache: a key of the bazel-disk family, or the path `/tmp/legion-bazel/disk-cache`.
It reads the key and the path as written, and with each `${{ inputs.<name> }}` replaced by the input's default or by the value a call gives it.

The repository cache is shared per OS and architecture, one entry per platform (`bazel-repository-<os>-<arch>-<sha>`, restored with prefix `bazel-repository-<os>-<arch>-`).
Every job on a platform resolves its external repositories from the same `MODULE.bazel` and `MODULE.bazel.lock` (the Go SDK, Go modules, Bun binary and workspace packages, `rules_go` and `gazelle`), so one repository cache per OS and architecture serves them all: two entries (`Linux/ARM64` and `Linux/X64`, ~0.46 GB together), where one for each of the 49 jobs would repeat the same archives (~7.62 GB).
A job whose build needs an external repository the shared entry lacks downloads it.
The repository cache is restore-only outside the fill: merge groups, pull requests, schedules and dispatches restore it and save nothing.

`bazel-units` runs `bazel/cache-fill.sh platforms`: one `(os, arch, runner)` leg per distinct OS and architecture across the jobs that restore the repository cache and `changes`.
`bazel-repository` runs one leg per platform via `bazel/cache-fill.sh repository <os> <arch>`, which runs `bazel build --config=ci --keep_going --nobuild //...`, then, on the platform the `changes` job runs on, `bazel mod graph --output=json` (the module graph bazel-diff reads in `changes`, whose module archives, rules_jvm_external's among them, no `--nobuild` analysis fetches), and `--nobuild` for every distinct `--config=<x>` batch used by jobs on that platform, then prunes `$REPOSITORY_CACHE` to entries touched or written during that fill.
`bazel-repository` runs configured `--nobuild` analysis rather than `bazel fetch --all`, which pulls foreign-platform toolchains no Linux runner uses: `--nobuild` executes zero build actions, resolves every toolchain and `select()` branch for the host platform, and updates repository cache mtimes so the working-set prune keeps what these commands read.

`bazel-superseded` needs `bazel-units` and `bazel-repository`, and runs `.github/scripts/cache-superseded.sh commit` once for each platform's base (`bazel-repository-<os>-<arch>`), keeping that base followed by `-<sha>`.
The `-` after a base separates architectures, so one platform's run deletes none of the other's entries.
Its delete step's own retry arithmetic is two platforms' passes, `2 x (325 + 3 x 325) = 2600 s -> 44 min`; `bazel-superseded` keeps `main`'s 15-minute limit (`.github/ci-budgets.md#the-budgets-note`), so the step is cut to 14 minutes, the most that fits inside 15 minutes less the job's other measured work (5 s, run 49075440758).

### Test-result inputs and execution evidence

The ci configuration reuses a test result whose action inputs match.
The Go, shell and Bun test macros add `external` to every `no-sandbox` or `requires-network` target, so those tests execute on every invocation.
This also covers the network-only image-package check, both moves-tool suites, the sessions Bun suite and envoy-client's long suite, whose remote dependencies are not represented by the sandbox.
`.github/actions/bazel-test` supplies `LEGION_TEST_RUNTIME_ID`, and `.bazelrc` passes it through `--test_env`, so the job's runtime identity is an input of every test action the ci configuration runs.
Each caller passes its `job.workflow_file_path` through the required `workflow` input, so the file is the one GitHub says defines the calling job, also in a step copied from another workflow.
The action refuses a missing or empty workflow file, then hashes that file plus `.github/ci-images.yaml` and `.github/ci-tools.yaml`, which contain the service images' immutable digests and runtime-tool versions.
Thus changing a service image, even at the same connection address, changes the test action key.
Editing a workflow changes the runtime identity only for jobs that call the action from that file; changes to the central image/tool pins change it for every caller.
The identity includes no run id or service container id that changes on every run.
Linked NATS server code and its version are already Go dependencies in the test action key.
Job-managed NATS services use the image digest in the workflow hash.
Tests that install or reach a standalone server outside those declared inputs remain `external`; no installed server is run or silently substituted while forming the key.
The service addresses, normal test environment, flags, sources, dependencies and declared data are Bazel inputs too.
These inputs invalidate a result when a pin changes.
For a test of a server the job starts, a matching key does not make a result eligible for reuse: the key holds nothing of that server's state (its roles, its rows, whether it answers), so a pass taken on one run says nothing of the same server on a later run.
So a test that uses the job's Postgres, through `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL` or `LEGION_TEST_PG_DSN`, carries `external` and executes on every invocation; the Bun suites that reach the job's NATS service through `LEGION_TEST_NATS_URL` run outside the sandbox and are `external` already.
That `external` may come from the target's own declaration, from the target a part inherits its tags from, or from `bazel/sh/defs.bzl#test_tags`, which adds it to a `no-sandbox` or `requires-network` target; each protects the test alike.
A part (`bazel/go/defs.bzl#go_test_part`) takes its target's tags unless it gives its own, which replace them, and either set passes through `test_tags`.
So a part whose tests use the service and that gives its own tags still carries `external`, named among them or added by `test_tags` for a `no-sandbox` or `requires-network` tag among them.
A part of such a target whose own tests use no service gives an empty list, `tags = []`, so that its result may still be reused.
A test of a server the job starts becomes eligible for reuse only if both of these hold: its target owns that server's lifecycle, starting the server from inputs its action holds and stopping it, as the linked NATS rig does; and that target's own results from a daily execution that reads no cached test result match the results `main` reused.
Until both hold, the test stays `external`.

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
  No CI step calls `services` yet, so each job's two service keys are the identities of no services that `runner` wrote.

- `--images-json` and `--settings-json` take named JSON objects for services outside `job.services`.
  Those declarations name immutable image bytes and effective settings, never connection coordinates.
  Names must not duplicate a job service.

- `.bazelrc` passes all three keys under `--config=ci`.
  The API targets inherit `LEGION_RUNNER_TOOLS` too (`env_inherit`), and not the two service keys: Bazel takes an `env_inherit` variable from the client environment over a `--bazelrc` file's value, and `runner` writes the identities of no services into the client environment.

Service JSON must be well-formed Unicode: invalid UTF-8 and unpaired UTF-16 surrogate escapes are refused before decoding can replace them.

These keys invalidate inputs but confer no cache eligibility.
The `cacheable` argument of the Go macros and shell `harness_test` and `step_test` macros is a per-target opt-out of automatic `external`, and no current target uses it.
Job-service tests keep their current tags until their lifecycle belongs to the target and their scheduled pair matches.

The BEP artifact retains reused logs but records their provenance in `test-results.jsonl`.
Only results with neither `cachedLocally` nor `executionInfo.cachedRemotely` become this run's Go execution events.
The CPU wrapper is not executed on a cache hit, and its old CPU evidence is not replayed.
`docs/testing/which-tests-a-ci-job-ran.md` explains the distinction.
A reused result keeps its undeclared outputs: on a local hit and on a disk-cache hit in a new output base, Bazel 8.9.0 lists `test.outputs/<file>` among the result's `testActionOutput` and writes it under the target's testlogs directory, so the pack targets' tarballs are under `test.outputs` whether the result ran or was reused.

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

Each job of this repository's runs that builds or tests reads and writes the Bazel remote cache in S3 through `.github/actions/setup-bazel`, with one role: the secret `LEGION_CACHE_WRITER_ROLE`, which a workflow passes as `cache-role` beside `LEGION_CACHE_BUCKET` and `LEGION_CACHE_REGION`.
Each ci.yaml job whose called job uses the cache passes the three cache secrets by name, through one YAML anchor (`cache-secrets`), never `inherit`, which would hand the called job every secret the run can read, and grants `id-token: write`, the scope the pinned AWS credential action needs to assume the role with the job's OIDC token: the `bazel-cache` permissions most jobs share, and the ci-images and worker-image jobs' own blocks, where worker-image.yaml's workflow-level block declares it for its build too.
The job `.github/workflows/ci.yaml#test` passes no secret, and of the file it calls it runs only `.github/workflows/ci-job-test.yaml#test`, which uses no cache.
The called workflows declare the three as optional `workflow_call` secrets.
A fork's run gets no secret, and a job with an empty cache input starts no cache: either runs its requested targets uncached.
So does each call that passes no secret: docs-pages.yaml's call of docs-site.yaml, dispatch-browser-nightly.yaml's of dispatch-browser.yaml, release.yaml's of worker-image.yaml, and the `dispatch-floor` calls of ci-job-plugin-pack.yaml from ci.yaml and release.yaml.
No list of refs narrows the cache: `deploy/aws/ci-cache/Pulumi.yaml` lets every OIDC subject of this repository assume the role from `ci.yaml` and the workflows it calls (`docs-site.yaml`, the `ci-job-*.yaml` files, `dispatch-browser.yaml` and `worker-image.yaml`).
Its trust still lists the retired `cache-upload.yaml` at `refs/heads/main`; removing the artifact uploader does not change that policy.
Changing that source does not apply the IAM policy; the owner applies it separately, and until the role's trust admits a workflow, the sign-in of each of its jobs is refused.
A sign-in that does not succeed fails setup.
Setup reports `remote-cache=true` only after bazel-remote starts.

The credential action sets `output-env-credentials: false`.
Its session credentials reach only the step that starts bazel-remote and bazel-remote's own environment, never `$GITHUB_ENV` or a Bazel command; a later process of the job that runs as the same user can read that environment.
The session lasts 3600 seconds (`role-duration-seconds`, the role's maximum) and bazel-remote does not renew it, so in a job that runs longer, the cache's lookups fail and their actions run on the runner, and its uploads fail, which the drain counts.
The step of `.github/actions/bazel-test` that runs the unit's Bazel commands, its queries among them, removes `ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `ACTIONS_ID_TOKEN_REQUEST_URL` from its shell before them, since the build events it writes, which the job uploads, record the client environment.
No other Bazel command of a job writes build events, and the sign-in that needs both variables runs earlier, in setup.
bazel-remote's private process log is not printed or uploaded, since its lines name the bucket.

The cache is the pinned `bazel-remote` row for the runner's architecture, fetched by `.github/scripts/ci-tools.sh`.
It listens on loopback, keeps each blob Bazel writes in its own directory, and queues the blob for the bucket; 16 uploaders send the queue to S3 over HTTPS in the background.
Its check of an action result's outputs stays on (its default; no `--disable_grpc_ac_deps_check`): it answers a lookup with a result only when every output blob the result names is in its directory or the bucket, so a result whose outputs did not all upload is a miss.
Bazel gets `--remote_upload_local_results=true`, a 10-second timeout, one retry with at most a one-second delay, and the failure circuit breaker: once at least 10 remote calls were made in 60 seconds and more than 10 percent of them failed, Bazel rejects every later remote call of the command.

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
The runner bounds the post step by the `timeout-minutes` of the step that added it (`Timeout` in actions/runner's `src/Runner.Worker/ActionRunner.cs`), and no setup-bazel step of a job that uses the cache sets one, so only the job's limit bounds it: its wait adds at most 60 seconds to a job whose uploads stay queued, and its count of the job's hits below reads each entry it served once, through one `xargs grep`.
Then the drain prints one line of the job's remote hits, `setup-bazel remote-cache-hits: build=<n> test=<n> unread=<n>`: the action cache entries the job read (`GRPC AC GET … OK`) and did not write itself (`GRPC AC PUT … OK`), each counted once, as test where the entry names an output under `testlogs/`, as build otherwise, and as unread where bazel-remote's directory no longer holds the entry.
Like the warning, the line holds counts alone.
`remote-cache.sh stop` stops only the recorded PID with the recorded Linux process start time: it is start's cleanup when a start fails, and the tests' entry point; no workflow step runs it.

The remote cache is the one store of the builds and test results a job reuses: setup-bazel sets no Bazel disk cache, so no job saves them in the Actions cache.
A hit the BEP marks `cachedRemotely` came from bazel-remote, which answers from its own directory before the bucket, so it is not by itself evidence that S3 served the action.
The `test-results.jsonl` execution classes distinguish execution from reuse; they do not measure S3 hits.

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
The two Bazel entries come to about 0.46 GB ([The cache footprint on main and the storage limit](#the-cache-footprint-on-main-and-the-storage-limit)), and a job restores one of them.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
What `main` holds against it:

- The families that are not Bazel's come to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`).
  The largest are `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (`ci-caches.yaml`, 1.8 to 2.9 GB each).

- Bazel's one family, the repository cache, comes to about 0.46 GB: one entry for each OS and architecture, the two entries a fill of `ci-caches.yaml` saves.
  One repository cache for each job, in place of one for each OS and architecture, would add about 7 GB.
  Builds and test results are in the remote cache in S3, outside this limit.

- So `main` holds about 19.1 GB that runs read.

That leaves no steady 30.9 GB of free room:

- A push to `main` saves its new entries before the old ones go: the Go jobs save about 8.9 GB and the Bazel legs about 0.46 GB, and `refill-superseded` and `bazel-superseded` delete the entries they replace only after every job of their fill has ended.
  When the two refills overlap, the total peaks at about 28.4 GB.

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
