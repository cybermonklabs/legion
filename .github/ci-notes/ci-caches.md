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
of docs-site.yaml, which it calls. Nor the Bun cache: .github/actions/setup-bun reads and writes it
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

A release is tagged minutes after its push to main (release-envoy-listener.yaml builds first), so
the push's own fill resolves the release before it, and the pull requests and merge groups after the
tag ask the release-comparison targets for the new one. So that workflow's release_publish job, once it has
tagged a release, dispatches ci-caches.yaml on main with `only: dispatch-builds`, which runs the
dispatch-builds jobs and the prepush-strace lookup alone: every other job's `if:` leaves that run out,
since a release changes none of their keys. A release changes no prepush-strace key either: that job
shares the Dispatch build jobs' condition, so the run spends one exact-key lookup on it and builds only
when main's entry is gone.

A dispatch with `only: bazel` runs the Bazel fill alone: the bazel-platforms, bazel-repository and bazel-superseded jobs, which save only the Bazel repository cache and its repo contents cache.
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

Six Go families are keyed on the runner's OS and architecture and the Go version the family's
module installs; go-envoy-infra also keys on the hash of its module files. Their readers are:

- go-daemon: ci.yaml's test legs, for targets that run host Go, and release.yaml's `legion_build`.
- go-envoy: ci.yaml's pull-request quality report, the browser embedder and nightly re-record jobs.
- go-envoy-test: ci.yaml's test legs, for targets that run host Go, and the browser multiprocess
  job, which builds the previous release's Dispatch server with cgo enabled.
- go-envoy-race: the retained race/docs lane and ci.yaml's arm64 test legs, for host-Go race builds.
- go-envoy-infra: the release-envoy-infra build and ci.yaml's test legs that need the infra module's
  host-Go vets or provider build.
- go-envoy-darwin-vet: the test-x86_64 leg whose part holds //packages/envoy:go_vet_darwin, for that
  vet alone (#what-the-go-envoy-darwin-vet-fill-builds).

A job restores a family only where its own host go reads one: a run step's go build, run, test or
vet, or a Bazel test that runs the host go outside the sandbox (setup-bazel's `export-go-env`), as
the test-arm64 legs' api_census_test, supervise_table_pins_test, legion-carry_test and textcheck
targets do. Bazel compiles a job's own Go tests with its own Go SDK and reads no family. The tests
of the plugin-pack and envoy-go-checks jobs, which the graph-only CI deleted and whose targets the
test-x86_64 legs run, read none: daemon_plugin_pack_test runs Oh My Pi, `bun pm pack` and tar, and
its host go reads no module; envoy-go-checks' targets hold no go_test, and its harnesses that name
go put a stand-in go on PATH.

The key carries `runner.arch` because Go's build cache holds the objects of the architecture that
compiled them: an entry an x86_64 runner filled gives an arm64 job its modules and none of its
objects. So a family is filled on the architectures its readers run on: go-envoy-race on
ubuntu-24.04-arm alone, go-envoy-darwin-vet on ubuntu-24.04 alone, and go-daemon, go-envoy,
go-envoy-test and go-envoy-infra on each runner
of their fill job's matrix. A leg builds what that runner's readers build: go-daemon's arm64
readers are the test-arm64 legs, whose host-Go tests load the daemon module
(#what-the-go-daemon-fill-builds-on-each-leg); go-envoy-test's x86_64 leg leaves both
agent-secrets' builds (#why-the-go-envoy-test-fill-builds-agent-secrets) and the API's counted test
binary (#why-the-go-envoy-test-fill-builds-the-apis-counted-test-binary) to the arm64 leg.

One Go setup per leg: the daemon's go.mod for go-daemon; the envoy module's for go-envoy,
go-envoy-test, go-envoy-race and go-envoy-darwin-vet; the infra module's for go-envoy-infra.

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

go-daemon keys on packages/daemon/go.mod's Go, which its readers set Go up from: the test-arm64 legs
of .github/workflows/ci.yaml, for the targets that run the host go, and the legion_build job of
.github/workflows/release.yaml on ubuntu-24.04. One leg per runner, because the key carries the
runner's architecture. Each push fills it again from its newest
entry (.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family).

Both legs build the vet behind the e2e tag (`go vet -tags e2e ./...`), the build the arm64
readers' host-go tests load the daemon module against. The darwin vet is left out: its darwin
objects, about 1.65 GB of build cache on a devbox, would ride in an entry every reader downloads.

The fill's x86_64 leg also builds the test binary of every package (`go test -c -o /dev/null ./...`)
and the race build of five packages, whose objects are cache entries of their own: internal/daemon,
internal/intake, internal/launcher, internal/sessionproxy and internal/shimwire. They were the
builds of the daemon-go job, which the graph-only CI deleted: the daemon's tests are Bazel targets
now, whose objects Bazel's own caches hold. The race build's one host-go reader was that job's
forced-order targets (`forced_order_daemon_test` and `forced_order_daemon_v2_15_3_test`):
forced-order.sh runs `go test -tags odatrace -race ./internal/testnats/` in the daemon module, in a
copy of go.work with absolute `use` paths and nats-server replaced by a hooked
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
service, and the build cache this entry holds is what a compile leaves.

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

## What the go-envoy fill builds, and why it runs no vet

go-envoy keys on packages/envoy/go.mod's Go, the module every job that restores it sets Go up from.
Each push fills it again from its newest entry
(.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family). One leg per
runner: its readers, dispatch-browser.yaml's embedder job and dispatch-browser-nightly.yaml's
re-record job, run on ubuntu-24.04.

The envoy job builds the three binaries scripts/e2e-local.sh builds in //packages/envoy/scripts:e2e_local: the
listener, the in-process NATS server's natsd and fixturebuckets, which provisions that server with
the buckets a listener copies. An -o ending in a separator names a directory, as
packages/envoy-client/test/envoy-stack.ts's build does, so the three main packages build in one
command. The test-arm64 leg's stack tests build none of them with the host go: they start Bazel's
build, //packages/envoy:envoy_stack_binaries (.github/scripts/ci-leg.sh prepare).

On x64 only, the fill also lists the dependencies of every darwin tagged-test set, which extracts the module sources the listener, natsd and fixturebuckets closure does not reach.
The envoy-darwin-vet fill restores this entry for its module cache (#what-the-go-envoy-darwin-vet-fill-builds), and its vet downloads each tagged-test module source the entry lacks.
The step runs `go_build_tags.py . darwin arm64` and lists dependencies with `GOOS=darwin GOARCH=arm64 go list -deps -test "$flag" ./...`.
The loop uses every generator selection, including empty and negated-tag selections.
ARM64 keeps its listener, natsd and fixturebuckets work, since that fill runs on ubuntu-24.04 alone.
The step sets `GOCACHE` to `${{ runner.temp }}/go-build-hydration`, a build cache of its own outside the saved `~/go/pkg/mod` and `~/.cache/go-build`.
`go list -test` writes each listed package's generated test main to the build cache (cmd/go/internal/list/list.go), and the go command writes an index of each module directory it reads there (cmd/go/internal/modindex/read.go).
In the default build cache those entries would be saved with the entry, and every x64 reader would restore them; the darwin vet reads its own build cache, not them.
The module sources still go to `~/go/pkg/mod`, since `GOMODCACHE` defaults to `$GOPATH/pkg/mod` whatever `GOCACHE` is (cmd/go/internal/cfg/cfg.go).

The fill leaves out the darwin vet's compiled objects: about 1.7 GB of build cache on a
devbox, which would ride in an entry every job that restores go-envoy downloads. go-envoy-darwin-vet
holds them, and only the leg that runs the vet restores it.

The envoy-darwin-vet fill gets its module sources from this one restore.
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

go-envoy-race holds the broad race build and the plain build of the connection sizing program
(`go run ./internal/dispatch/store/cmd/connections`). The envoy-race job fills it on
ubuntu-24.04-arm on every push to main.
The retained native `envoy-go-race-docs` job restores it for its `go test -race` run and sizing
step. Bazel's own caches hold the moved targets' objects.

The following forced-order reader analysis and measurements predate the graph-only job cut.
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
The retained native envoy-go legs read this fill's test binaries, package objects and modules through `scripts/database-skips.sh`.
The `go-checks` job of ci-results.yaml also runs a host `go test` on any package a `.dispatch/spec` check names (none is named today).
The moved suites run as Bazel targets, whose test binaries Bazel's own caches hold; a target that invokes the host go still needs the package objects and modules of that nested build.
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
The test-x86_64 legs, on ubuntu-24.04, are the build's readers: the pi-legion suite runs there, and each leg restores go-envoy-test after go-daemon (.github/ci-notes/ci-job-test-x86_64.md#why-the-legs-restore-go-envoy-test-after-go-daemon), so the arm64 leg builds none of it.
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
no compile's action ID holds the output's path. Only the arm64 leg builds them: cmd/cipher's tests
run in ci.yaml's test-arm64 legs, which restore go-envoy-test on ubuntu-24.04-arm, and no reader of
the x86_64 entry builds agent-secrets (#the-go-families-their-readers-and-their-runners).

Measured at main 3f98b94d7360, linux/amd64, in a 2-CPU pod, from an empty build cache: the
fill's untagged and three tagged linux builds took 74 s. After them, each of the test's four
builds, run as cmdtest runs it, compiled no package and linked once, where a tag the fill does not
build (`-tags=cipher_no_aws,cipher_no_gcp`) compiled two, the registry and main. In CI before the
fill made those builds, the test took 22.79 s of envoy-go leg 2, and its tagged subtests 1.87 s
(aws), 1.65 s (gcp) and 2.15 s (memory) (merge-group run 46515898707, job 142201218176): the
untagged build in the parent test compiled the closure, and each tagged build after it compiled
the registry and main again.

## What the go-envoy-darwin-vet fill builds

go-envoy-darwin-vet holds what //packages/envoy:go_vet_darwin compiles: the standard library and
every package the envoy module builds for darwin/arm64 under each tag set go_build_tags.py prints,
with their vet results, in a build cache directory of its own, `${{ runner.temp }}/go-build-darwin`.
The envoy-darwin-vet job fills it on ubuntu-24.04 on every push to main, from the family's newest
entry (#why-each-fill-builds-on-the-newest-entry-of-its-family), and keeps only what the vet used
(#why-each-fill-keeps-only-what-its-own-build-used). Its vet step is the target's command
(bazel/go/defs.bzl, go_vet_darwin), run in packages/envoy with that directory as GOCACHE, after a
restore of go-envoy for its module cache (#what-the-go-envoy-fill-builds-and-why-it-runs-no-vet).

Its one reader is the test-x86_64 leg whose part holds that vet. `ci-leg.sh restores` writes
go-envoy-darwin-vet=true for that label alone, and the leg then restores the entry into the same
directory and writes LEGION_DARWIN_VET_GOCACHE, which names it, to GITHUB_ENV. The vet inherits the
variable and takes it as its GOCACHE, in place of the one .bazelrc's `test:ci --test_env=GOCACHE`
gives every test, so its darwin objects come from this entry, and it writes them into no directory
another test of the leg reads. No other leg restores the entry, a pull request and a merge group
save nothing, and refill-superseded deletes the entry each fill replaced. The daemon's and the
infra module's darwin vets run in test-arm64 legs, which set no such variable: the infra module's
reads its darwin objects from go-envoy-infra, and the daemon's compiles its own in each run.

A family of its own, because any entry that held these objects would carry them to each job that
restores it: the envoy fill leaves them out of go-envoy for that reason, and go-envoy-test, which
every test leg restores, would carry them to each leg that runs no darwin vet. A directory of its
own, so the fill's restore of go-envoy puts nothing in what it saves, and the leg's restore unpacks
into an empty directory and not over the entries that go-daemon and go-envoy-test extracted. Its
restore-keys name the Go version, which the legs' go-daemon and go-envoy-test restores leave out:
the entry holds build objects alone, which Go keys on the toolchain, so another Go's entry would be
a download that serves nothing. A reader of an older entry never links an object of another
closure (#the-envoy-race-lanes-family): each package that changed since compiles again.

A warm vet can miss one fault a cold vet finds. Go 1.27.3 keys a package's vet result on the
files the package compiles and leaves out its ignored files, the ones no tag set compiles. So a
change that only breaks a build line in such a file, such as a `// +build` line that disagrees with
its `//go:build` line, reuses the cached result and passes, where a vet on an empty build cache
fails it (`+build lines do not match //go:build condition`): reproduced in a scratch module, exit 0
warm and 1 cold. The fill restores the newest entry too, so it is warm as well; a cold vet runs
only after a Go version change or when GitHub evicts the family.

The family and its directory are those of the envoy-darwin-vet job that the graph-only CI deleted
with its one reader, envoy-go-build. Main kept that job's last entry,
`go-envoy-darwin-vet-Linux-X64-go1.27.3-4e54d8a5079f3d14d0cf0dcbce176686c1516e2f`, 1,012,960,314
bytes of the eleven sets' objects: the first fill restores it, and refill-superseded deletes it
once that fill has saved.

Measured on ubuntu-24.04, in the scratch runs of a branch that ran only this fill and the vet:

- The fill, from an empty darwin build cache: the vet step 519 s, the job 578 s (run 49633076529,
  job 152859206328). From main's entry above: its restore 33 s, the vet 144 s, the save 9 s, the
  job 240 s (job 152859205734). Both kept the same 14,217 entries, 3,888 MB on disk, and the saved
  entry is 774,511,255 bytes.
- The next fill, from that saved entry, over one line added to
  internal/dispatch/store/access_changed.go: its restore 24 s, the vet 241 s, which wrote 1,955
  entries (1,972 MB) and kept the same 14,217 (run 49643268094, job 152895657569).
- The vet over the same line, as a test-x86_64 leg runs it (the leg's go-daemon and go-envoy-test
  restores, setup-bazel with export-go-env, `bazel test --config=ci`), in the same run. On the
  saved entry: 243.3 s and 251.5 s, the entry's restore 23 s and 20 s (jobs 152895658012 and
  152895658132). On the leg's GOCACHE alone: 506.6 s and 384.8 s (jobs 152895658425 and
  152895658103), against 545.8 s in a test-x86_64 leg of run 49611523548
  (#why-the-darwin-vet-runs-two-tag-sets). Both restored the same go-daemon and go-envoy-test
  entries; the vet on the saved entry left the leg's GOCACHE at 9,662,454,811 bytes, and the vet
  without it at 13,729,159,017.

So over a change below internal/dispatch/api the vet takes 247 s on the entry against 446 s
without it, at the means of the two readings each way. The entry does not take the rest away:
that change compiles and vets again the store package and every package that imports it, under
both tag sets, which is what the fill's 1,955 new entries are.

## Why the darwin vet runs two tag sets

go_build_tags.py folds a file a later set can take into that set rather than adding one (its
header says how), so the envoy module's darwin vet runs two sets where it ran eleven. The eleven
were every tag, then every tag but one for each of the ten tags a `//go:build !tag` file needs
left out. Each of the ten later sets had been added for one such tag, and four of them changed the
export data of a package that internal/dispatch/api imports (identity/boot under cipher_no_github,
cipher_no_google and cipher_no_kubernetes, mergebot under merge_bot_runtime_fast), so each
compiled dispatch/api and vetted it again, its compile alone 42 to 70 s each time on the devbox: a
change below dispatch/api compiled and vetted it five times, where the two sets do it twice. The
files the sets compile are the same 8,106 for darwin/arm64 and 8,201 for linux/amd64, read with
both versions of the script at main 7a5969af.

The first set also leaves out each tag the module names only as `!tag`, the seven `cipher_no_*`,
where go list shows that leaving them out loses no file; the read is one more go list. A first
fold kept them in the first set, so its second set dropped them and compiled identity/boot with a
different init (its github, google and kubernetes files) and every importer of boot, dispatch/api
among them, again. The two sets differ only in onepasswordlive and gcplive: the merge bot's
merge_bot_runtime_fast tag, the third difference, went with #9692, which gives the merge bot its
test intervals at run time.

The vet now runs as //packages/envoy:go_vet_darwin in a test-x86_64 leg. Until it had a family of
its own (#what-the-go-envoy-darwin-vet-fill-builds), it ran over the Go build cache the leg
restores, which setup-bazel's export-go-env hands it: go-daemon, then go-envoy-test, and
go-envoy-infra as well where the part holds a test of the infra module. go-daemon and
go-envoy-test hold no darwin object. go-envoy-infra's fill runs the infra module's darwin vet, so
that entry holds the darwin standard library and the darwin objects of the packages the two
modules share. The three legs measured on that cache restored no go-envoy-infra, so each set
compiled every package of its darwin build: 545.8 s with the two sets (run 49611523548, job
152793902218), 572.3 s and 643.3 s with main's eleven (run 49611481386, job 152787036605; run
49615939433, job 152808863833).

Measured on ubuntu-24.04 before that move, in runs of branches that ran the envoy-go-build job
alone, each over one line added to a store file and its own version's fill of the superseded
go-envoy-darwin-vet family: the step took 563 s with the eleven sets (run 49573948689) and 215 s
with the two (run 49594628338), and the job 944 s and 493 s. The first fold's split took 312 s and
661 s (run 49573998189), an upper bound for the two sets. That family's fill of the two sets, from
its eleven-set entry (ci-caches run 49593630786), took 55 s for the first set and 48 s for the
second. Earlier, on a shared devbox, each version on its own cache
filled at 5284aea0 and then read at 9c05e999: 390 s for the eleven sets and 182 s for the first
fold's split; with the added store line, 373 s against 171 s.

dispatch/api now compiles once a vet. Until #9692 it compiled once per set: intervals.go and
intervals_fast.go, chosen by merge_bot_runtime_fast, gave mergebot's exported constants different
values, and no one set compiled both, so the second set compiled mergebot with different export
data and every package that imports it again, at most the second set's 48 s in that fill. Now the
second set changes only onepasswordlive and gcplive files: test files, and
internal/cipher/secretstore/onepassword/onepasswordtest/live.go, which dispatch/api does not import
(`GOOS=darwin GOARCH=arm64 go list -deps ./internal/dispatch/api` at main 07a87092).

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
for go-daemon, go-envoy, go-envoy-test and go-envoy-race, and its zips command alone for
go-envoy-infra, which builds from nothing and runs no begin. The go-envoy-darwin-vet fill runs end
too, on the go-envoy entry it restores for its module cache; its save holds only its own darwin
build cache directory, so the zips it deletes are in no entry and the delete changes nothing it
saves.
A job that does need a zip downloads it again, as it downloads a module the entry never held.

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
job restores, keyed on the model's Lean toolchain pin, and the earlier Dispatch builds that the
release-comparison targets use, each keyed on a release commit and the build script's hash.
The prepush strace recorder (`prepush-strace`) is described in [The prepush strace recorder](#the-prepush-strace-recorder).
The Bazel repository cache is described in [The Bazel caches](#the-bazel-caches).

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: dispatch-browser.yaml's
shard and alone jobs run in the image this repository builds, which carries both, and
check-workflow-files.sh rule 14 refuses a save whose restore no job makes.

## What the refill-superseded job deletes, and why it is a job of its own

The entries of go-daemon, go-envoy, go-envoy-test, go-envoy-race and go-envoy-darwin-vet that the fills replaced are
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
own. Unlike the other families, its key also carries the hash of the workspace and module files
that choose the module versions it builds (`go.work` and `go.work.sum`, and the `go.mod` and `go.sum`
of all four modules). A key naming only the Go version would be refreshed only by a Go bump.
A push to main that changes the module files instead misses the lookup and fills a fresh entry.
A reader restoring an older entry by prefix builds whatever changed: Go checks each object's
inputs. The fill retains both runner architectures; release-envoy-infra.yaml's build restores
the x86_64 entry. envoy-infra-superseded deletes the entry each filled leg replaced.

The job's outputs name the key each leg looked up, and whether it filled it, under names of that
leg's architecture: a matrix job's outputs are combined from its legs, and an output both legs set
holds the value of whichever leg ended last. envoy-infra-superseded keeps each filled key, deletes
the entries it supersedes (this ref's go-envoy-infra entries of the same runner and Go with an older
module-file hash), and runs only after a fill.

The fill keeps both host-Go vets with the live-test tags, for linux and darwin, on both legs.
On ubuntu-24.04 it also compiles the test binaries of release-envoy-infra.yaml's plain
`go test ./...`, without running them.
The test legs of ci.yaml whose part holds a test of the infra module (`ci-leg.sh restores`) read it
for the infra tests that run the host go: `go_vet_live` and
`go_vet_darwin` in test-arm64, and in test-x86_64 `plugin_schema`, whose stamped `go build` of the
provider links what the fill's test binaries compiled (`-ldflags -X` changes only the link).
Without the entry, run 49317923722's `test-x86_64 (2)` compiled the Pulumi SDKs from nothing
(7.3 GB at the leg's lowest memory) and `plugin_schema` passed its 900 s timeout.
The moved infra race and live targets are Bazel runs under `--config=race` and `--config=natslive`.
rules_go compiles their `go_test` targets into Bazel's own caches, not into this host-Go entry,
so the fill makes neither of those test builds.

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

The release-comparison targets in the `test-x86_64` legs of ci.yaml use earlier Dispatch builds
beside this tree. The fill resolves `previous`, `first-rollout`, `base` and `retry-rollback` through
`packages/envoy/scripts/dispatch-build-prepare.sh resolve`: the newest legion-envoy-v* release in
main's history, and the `FIRST_ROLLOUT_COMMIT`, `BASE_COMMIT` and `RETRY_ROLLBACK_COMMIT` lines of
`dispatch-build-pins.txt`.
The legs restore those entries; a target with no matching entry builds the requested commit and
saves nothing. ci-caches.yaml's dispatch-builds job fills the entries in main's scope, which every
pull request and merge group reads.

The deleted dispatch-two-builds job saved them in its run's own ref before the fill took over.
A merge group's entry reached no later run and a pull request's only that pull request: on
2026-11-23, 25 such entries held 12.2 GB of the repository's cache and main held none, and on
2026-11-22, 308 of 351 successful jobs built the previous release again (107 s at the median,
11 s to restore it).

Each key is the key that the `test-x86_64` legs of ci.yaml restore, with the build script's hash
and the resolved commit. Each is looked up first, so an unchanged key builds nothing.
The dispatch-builds job runs on each push to main and again once release-envoy-listener.yaml has
tagged a release ([When the workflow runs, and why it has no paths](#when-the-workflow-runs-and-why-it-has-no-paths)).
It runs on ubuntu-24.04, the runner of the `test-x86_64` legs.

The keyed-write rollback build (`retry-rollback`) uses the previous-build cache family and path, because the cache version includes the path, so the `test-x86_64` legs restore it with the previous-build key of its commit and move it aside, as the fill does after a miss saves it, so the previous build's own restore and build start from an empty path.
Where the previous release is that commit, the previous build's entry serves both.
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

Two restores read the elan home: the test-arm64 legs of ci.yaml, where the Lean model's targets
run, and ci-results.yaml's job formal-models, where a program check names a Lean model. Both
restore the same elan home today. The airlock's `lean-toolchain` names the only Lean
toolchain, so both restores and ci-caches.yaml's elan job hash that file. If a second model needs
another Lean toolchain, add its key to both restores and to the elan job.
The key includes the runner's architecture because elan and the toolchain are its binaries.
The elan job runs no setup-go and fills no Go family. install-elan puts elan under $RUNNER_TEMP/elan and
`lake build` downloads the named toolchain into it on a miss, which is the whole of what is saved.
The elan job runs on ubuntu-24.04-arm, the runner both readers use.

## The fuzz corpus family

ci-results.yaml's job formal-models restores its family `models-fuzz-corpus-<os>-<arch>-` at both
depths, where a model fuzzes, and saves it at the depth deep alone: the schedule's save is main's,
and a branch's deep call saves to that branch's cache scope, which main does not read.

Nothing prunes the family. GitHub evicts an entry no run has read for 7 days, and a restore
reads only the newest entry of a prefix, so the family holds about a week of entries for each ref
that saves.

## The entry the targets job restores

`targets` restores the shared Bazel repository cache and starts the remote cache, as the test legs do: its selection runs `ci-executed` and the graph checks through `bazel run`, and without the cache it built them and the Go builder from nothing on every run, 43 s of a 145 s job in run 49183301731, while every leg waited on it.
`.github/scripts/ci-targets/impacted.sh` runs bazel-diff between base and head on the pull_request route and stores no diff result between runs; the other routes select every test.

## The Bazel caches

Every job of ci.yaml that runs Bazel sets it up through `.github/actions/setup-bazel`, which configures a repository cache (`--repository_cache`) at `/tmp/legion-bazel/repository-cache` and restores it from the Actions cache.
[Why the caches are at /tmp/legion-bazel](#why-the-caches-are-at-tmplegion-bazel), at the end of this section, says why that path and not one under `runner.temp`.
`.github/workflows/ci-caches.yaml` fills it on every push to main (and on a workflow_dispatch with `only: all` or `only: bazel`) in three jobs: `bazel-platforms`, `bazel-repository` and `bazel-superseded`.

No job sets, restores or saves a Bazel disk cache.
The remote cache in S3 ([The remote cache](#the-remote-cache)) holds the builds and test results a job reuses, for main, merge groups and pull requests alike, so no job of ci.yaml saves a Bazel entry in the Actions cache.
Rule 14's `check_no_bazel_disk_cache`, which `check_cache_round_trip` calls, refuses an `actions/cache` step of any workflow or local action that names a Bazel disk cache: a key of the bazel-disk family, or the path `/tmp/legion-bazel/disk-cache`.
It reads the key and the path as written, and with each `${{ inputs.<name> }}` replaced by the input's default or by the value a call gives it.

The repository cache is shared per OS and architecture, one entry per platform (`bazel-repository-<os>-<arch>-<sha>`, restored with prefix `bazel-repository-<os>-<arch>-`).
Every job on a platform resolves its external repositories from the same `MODULE.bazel` and `MODULE.bazel.lock` (the Go SDK, Go modules, Bun binary and workspace packages, `rules_go` and `gazelle`), so one repository cache per OS and architecture serves them all, about 280 MB an entry, beside an entry of [the repo contents cache](#the-repo-contents-cache), about 760 MB, for each platform a job restores that on.
A job whose build needs an external repository the shared entry lacks downloads it.
The repository cache is restore-only outside the fill: merge groups, pull requests, schedules and dispatches restore it and save nothing.

`bazel-platforms` runs `bazel/cache-fill.sh platforms`, which follows ci.yaml's jobs and locally called workflows for one `(os, arch, runner, repo_contents)` leg per distinct OS and architecture of a job whose setup-bazel step restores the cache, where `repo_contents` says whether any of those jobs also restores the repo contents cache.
`bazel-repository` runs one leg per platform via `bazel/cache-fill.sh repository <os> <arch>`, which empties the repo contents cache, runs `bazel build --config=ci --keep_going --nobuild //...`, then, on the platform the `targets` job runs on, `bazel mod graph --output=json` (the module graph bazel-diff reads in `targets`, whose module archives, rules_jvm_external's among them, no `--nobuild` analysis fetches), and then `--nobuild` over that platform's class population (the tests of each class whose test job runs there, without those tagged ci-inner), then prunes `$REPOSITORY_CACHE` to entries touched or written during that fill, and saves the repository cache, and, where the leg's `repo_contents` is true, the repo contents cache as a second entry.
Every leg names the contents cache with setup-bazel's `repo-contents: 'name'`, which writes the rc line without restoring the last entry, since the fill deletes it before its first fetch; a leg whose platform no job restores it on saves none.
`--nobuild` executes zero build actions, resolves every toolchain and `select()` branch for the host platform, and updates repository cache mtimes so the working-set prune keeps what these commands read.
Since the emptied contents cache holds no repository, the fill fetches each one afresh, so every download a repository needs is read again and kept.

`bazel-superseded` needs `bazel-platforms` and `bazel-repository`, and runs `.github/scripts/cache-superseded.sh commit` once for each platform's base `bazel-repository-<os>-<arch>`, and for `bazel-repo-contents-<os>-<arch>` where the platform's `repo_contents` is true, keeping each base followed by `-<sha>`.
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
The fill of [run 49529174555](https://github.com/cybermonklabs/legion/actions/runs/49529174555) (a branch's `only: bazel` dispatch) left 2.9 GB, 2.6 GB of it contents, saved as one entry of 766 MB on Linux/X64 and 759 MB on Linux/ARM64, where the entry without contents is 281 MB and 276 MB.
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

The measurements above are of the job shapes that ran these tests before the build-graph change: the daemon-go race jobs, the dispatch-browser jobs and envoy-go-build, each of which set `repo-contents: 'true'`.
ci.yaml's `test-arm64`, `test-x86_64` and `test-browser` legs now run those tests, so they set it, and the other jobs that set Bazel up restore what they restored before.
What a leg of each class saves is the saving of the tests packed into it, which the measured shapes name test by test: the race tests above, which ran in one leg each, and a browser shard's data build.
With the cache in every job, the shape of contracts would add 14 s to each job that fetches few repositories.
Not measured on the new leg shapes: how a leg's saving divides when the selector packs the same tests differently, and the legs that run no test whose analysis fetches many Go repositories.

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
`.github/scripts/ci-targets/impacted.sh` hashes the base commit with bazel-diff in a detached worktree of its own, and bazel-diff, which it runs without `--noBazelrc`, starts Bazel there in the job's environment, so Bazel reads `~/.bazelrc` there as it does in the checkout.
`common` reaches `mod`, `query` and every other command in both, with or without `--config=ci`, and no module or lock file of either commit changes.

When a change makes the graph select another version of `rules_jvm_external` and GitHub refuses that version's URL too, add the two rules for that URL beside the 6.3 rules, and neither move nor replace the 6.3 rules.
`impacted.sh` hashes a commit of `main` as the base with the head's setup, so while `main`'s graph selects 6.3 the base still fetches the 6.3 archive, and a head without the 6.3 rules sends that fetch back to GitHub, which can fail its own `targets` job.
Remove the 6.3 rules once `main`'s graph no longer selects 6.3.
GitHub refuses the 6.3 URL often but not every time, so a fetch that GitHub serves does not show that the refusals ended.

`.github/actions/setup-bazel/downloader-config.test.sh`, a harness the `test-arm64` legs run after their `setup-bazel` step, holds the routing and the integrity above with the pinned Bazel.

### Test-result inputs and execution evidence

The ci configuration reuses a test result whose action inputs match.
The Go, shell and Bun test macros add `external` to `requires-network` and, by default, `no-sandbox` or `local` targets.
The Go and shell macros and `with_tools_test` can opt out for `no-sandbox` or `local`; the Bun macros cannot.
This also covers the network-only image-package check, both moves-tool suites, the sessions Bun suite and envoy-client's long suite, whose remote dependencies are not represented by the sandbox.
Runtime inputs come from the declared producers, not a hash of the caller workflow.
`runtime-inputs runner` records actual host executable and resolved-library bytes, including the
host formatter, Git helpers/templates, GCC support files, the files python3 loads for PyYAML and
libpq, and architecture, as `LEGION_RUNNER_TOOLS`.
The service step of `.github/scripts/ci-leg.sh` calls the same Go writer's `services` mode over the
job's own container alone (test-browser's image and options; a host leg passes none), which every
test of a container job runs in.
It records it as `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS`.
The job's services are not passed: a test that reads one is
`external` (below), so it executes on every invocation, and their identities in every test's key
re-keyed each leg's cacheable tests, which read none of them, at each change of their image.
No hash of `.github/ci-tools.yaml`, `.github/ci-images.yaml` or `.bazelrc` is a test input either:
Bazel keys what an option line changes in a test's action, a tool a test runs from the runner is in
`LEGION_RUNNER_TOOLS` or a declared tool, and the pinned Oh My Pi, Claude Code, uv and Codex are
installed at a path that names the pinned bytes, which only the targets that run them inherit
(`LEGION_TEST_OMP`, `LEGION_TEST_CLAUDE`, `LEGION_TEST_UV`, `LEGION_TEST_CODEX`).
Postgres read-back remains a separate check of the requested settings.
The values are explicit `test:ci --test_env` entries in the frozen runtime rc file, which both
ordinary and daily invocations verify and read; a target must not override them with `env_inherit`.
Source/data/tool edges and the public target's arguments, environment, constraints, race/stamp and
deadline options are Bazel inputs. A caller comment or unrelated job edit changes none of these
unless the target declares that file as data. Browser run identity is not a test action input.
Linked NATS server code and its version are Go dependencies, not job containers.
The finite runner-tool set does not establish host Docker/kernel state, arbitrary installed packages
or every generated payload. Native browser/Postgres/SeaweedFS payloads, test-owned judge and other
containers, bind-mounted configuration and retained direct browser callers still have coverage gaps;
their affected targets stay `external`. No identity change removes that protection or makes an
uncovered runtime dependency eligible for caching.
Use an executed test spawn's compact log or its observed environment to prove the values the real
test consumed; an analysis query does not expose that environment and does not apply `test:ci` entries.
For a test of a server the job starts, a matching key does not make a result eligible for reuse: the key holds nothing of that server's state (its roles, its rows, whether it answers), so a pass taken on one run says nothing of the same server on a later run.
So a test that uses the job's Postgres, through `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL` or `LEGION_TEST_PG_DSN`, carries `external` and executes on every invocation; the Bun suites that reach the job's NATS service through `LEGION_TEST_NATS_URL` run outside the sandbox and are `external` already.
That `external` may come from the target's own declaration, from the target a part inherits its tags from, or from `bazel/sh/defs.bzl#test_tags`, which adds it to a `no-sandbox` or `requires-network` target; each protects the test alike.
A part (`bazel/go/defs.bzl#go_test_part`) takes its target's tags unless it gives its own, which replace them, and either set passes through `test_tags`.
So a part whose tests use the service and that gives its own tags still carries `external`, named among them or added by `test_tags` for a `no-sandbox` or `requires-network` tag among them.
A part of such a target whose own tests use no service gives an empty list, `tags = []`, so that its result may still be reused.
A test whose target starts its servers itself is eligible for reuse on the terms of every other test: its target names them in `services` (`bazel/go/services.bzl`), its action starts them from the pinned binaries in its runfiles and stops them, and it runs under linux-sandbox with `block-network` ([The sandbox](#the-sandbox)), so it reaches no server and no address outside its declared inputs.
Such a target reads no job's server: one that names `job_services` keeps `external` (`bazel/go/defs.bzl#service_test_tags`), and so does one tagged `requires-network`; one tagged `no-sandbox` or `local` keeps it unless it opts into caching with every input declared and any services target-owned.
Neither a test's duration nor a comparison of its own results is a condition of its eligibility.
The scheduled run of `main` runs the targets tagged `daily-compare` again with no cache and compares each result with the cached one (`.github/scripts/ci-leg.sh`, its `daily` step).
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
  A fresh runner's first read of each of the 1,600 to 2,000 files `runner` reads waits on the disk, 3.1 to 8.3 s in all (runs 49516468842 and 49521914460), so in a job that is to use the remote cache `setup-bazel` starts `warm-runner-inputs.sh` in the background right after its cache decision: it reads the programs `runner_tools.txt` names, their libraries and the PostgreSQL programs' libraries, GCC's `cc1` and `lto1`, the PostgreSQL trees and the locale data while Bazel installs and the caches restore.
  The identities step does not wait for it: both read through one page cache, so a file both read comes from the disk once.
  `runner` then took 0.4 to 1.1 s (run 49521914460).
  The warm-up changes no key: `runner` reads every byte itself, and a file the warm-up missed is read from the disk.
  `runner_tools.txt` holds one name to a line, each line ended by a newline, so that `runner.go`, which splits on any white space, and the warm-up, which reads a line at a time, read the same names; `TestRunnerToolsListHoldsOneNameALine` fails on any other line.
  The runner key holds executable bytes, their loader-resolved library bytes, Git's exec-path helpers and init templates, GCC's explicitly resolved helper programs and support objects, the files the runner's python3 loads for `import yaml` (each PyYAML module's source, and the cached bytecode python3 runs in its place) and for the libpq that `ctypes.util.find_library("pq")` names (the file holding the `PQconninfoParse` that `scripts/e2e/lib/loopback-dsn.py` calls), with their libraries, and the host's PostgreSQL (`host_postgresql`).
  The programs are the names in `tools/bazelci/runtimeinputs/runner_tools.txt`, which `runner.go` embeds as `runnerTools`: the host programs that a census of the call sites found a test whose result may be reused running, where no declared tool supplies them, and every program a PATH-shim observation of every cacheable test (runs 49518198959, 49518205898 and 49518213053) saw run, whether or not it could tie the call to a test, since a test that starts a program with an environment of its own hides its name from the observation; from those of the shared wrappers (`bazel/go/wrapper.sh` runs `tee`, `bazel/sh/harness.sh` runs `cp` and `date`, and Bazel's own `test-setup.sh` runs `whoami` and `file` in every test) to those of one check (`database-skips.sh` runs `comm` and `paste`), and the `ldd` the runner code itself runs.
  A program that is not on the runner is null, so a runner without it and one with it have different keys: a test that skips where the program is missing (`workspace_test` without `codegraph`) is not served on a runner that has it.
  A copy first on `PATH` with the same bytes gives the same key, so a rerun reuses its results; one changed byte gives another key.
  A test that starts to run another host program adds it to that list or declares it as a tool (`bazel/tools/defs.bzl`): the key holds no program the list does not name.
  `host_postgresql` holds what Debian's and Ubuntu's `postgresql-<major>` packages put off `PATH`, for each major: the programs of `/usr/lib/postgresql/<major>/bin` with their libraries, and the files of `/usr/lib/postgresql/<major>/lib` and `/usr/share/postgresql/<major>/extension`.
  `/usr/bin/psql` is postgresql-common's `pg_wrapper`, which runs the newest major's `psql`, so the name `psql` alone keys only the wrapper.
  `host_locales` holds the files of `/usr/lib/locale`, glibc's `locale-archive` and each locale's own directory: what `locale -a` lists, which an `initdb` on the runner (`dev_postgres_test`'s and `legion-testpg`'s, both of the pinned PostgreSQL 18 of `//bazel/postgres`, and the Dispatch e2e shards') turns into one collation for each locale, so which collations a test's database has, and how it sorts with them, is in the key.
  The magic database that `file` reads is not keyed: Bazel's `test-setup.sh` runs `file` only for the MIME column of a test's undeclared-outputs manifest, which decides no result.
  It does not scan every system library, walk GCC's entire directory or read python3's standard library, which ships in one package version with the python3 binary whose bytes it holds; Git's hard-linked helper aliases share one content read.
  A program that is a script holds only the script's own bytes: `npm` is a 54-byte entry point into npm's tree, which the runner images install with the `node` whose bytes the key holds, and `shasum` is a perl script whose `Digest::SHA` moves with the hashed `perl` the same way.
  The terminfo database that `tput` and `tmux` read is not walked either: Ubuntu's `ncurses-base`, which installs it, and `libtinfo6`, whose bytes the key holds as their library, are built from one `ncurses` source version, so the key moves with it only through that library.
  The PostgreSQL repository separately resolves the declared clients with their bundled libpq, watches the exact host libraries and loader mapping, and declares `host-runtime.json` with their byte digests as a test input.
  This covers client 18 even when a different client is on the host PATH, without hashing unrelated host libraries in every setup job.
  These identities record actual content, not version banners or a weekly runner image name.

- `services` takes a job's service containers by name with `--services-json` (CI's legs pass none) and prints `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS`.
  Image identity holds each service's pinned manifest reference and the actual platform image digest read from its container.
  Settings hold the actual command, entrypoint, sorted environment, user, working directory, health check and resource/security settings from Docker.
  Container IDs are lookup handles only; IDs, hostnames, networks, published ports and connection addresses are absent from the identities.
  With `--bazelrc <absolute path>` it prints nothing and writes the two identities to that file as `test:ci --test_env=NAME=value` lines, replacing the file only when both are computed.
  The service step of `.github/scripts/ci-leg.sh` calls the program's `services` mode over the job's own container, as `--images-json` and `--settings-json` (`BROWSER_IMAGE` and `BROWSER_CONTAINER_OPTIONS`, which test-browser sets and a test-browser leg fails by name without); a Playwright test-browser leg calls its `browser <lane>` mode instead, which reads the same container with the shards' other inputs.
  Its ordinary and daily test commands read the resulting frozen runtime rc file with `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`.
  The lines are `test:ci`, not `test`: `--config=ci` on the command line expands the `test:ci --test_env=NAME` line in `.bazelrc`, which takes the client's value, after every plain `test` line of every rc file, and before the `test:ci` lines of a `--bazelrc` file; so the file applies only to a command that passes `--config=ci`.
  Browser shard jobs build the program in their own step and call `browser <lane>` to record
  browser service identities in `GITHUB_ENV` before their configured run.

- `--images-json` and `--settings-json` take named JSON objects for services outside `job.services`, such as a container job's own container.
  Those declarations name immutable image bytes and effective settings, never connection coordinates.
  Names must not duplicate a job service.
  The Dispatch browser shard job writes its service `dispatch-browser` with the same program's `browser <lane>` kind, which reads the contracts, the generated API files, the leg's tools and the container's PostgreSQL server with the same readers as `runner`; the web app and the Go programs the legs run are Bazel outputs the targets declare, so no projection reads them.

- `.bazelrc` passes all three keys under `--config=ci`.
  A target must not override a frozen key with `env_inherit`: Bazel takes an `env_inherit` variable from the client environment over a `--bazelrc` file's value.

Service JSON must be well-formed Unicode: invalid UTF-8 and unpaired UTF-16 surrogate escapes are refused before decoding can replace them.

These keys invalidate inputs but confer no cache eligibility.
The `cacheable` argument of the Go macros, shell `harness_test` and `step_test`, and `with_tools_test` opts a target out of the `external` that `no-sandbox` or `local` adds; the full-lane and pull-request browser shards use it.
It never lifts the `external` of a target that reads the network (`requires-network`) or a job's server (`job_services`, which a part of such a target takes too).
A test of a job's server keeps `external` until its target starts that server itself.
The URLs of the job's servers reach a test only through its macro, which adds them to its `env_inherit`: every one to an `external` target, and to a Go service owner those of its `job_services` alone (`bazel/go/services.bzl#JOB_URLS`); a `harness_test` service owner, always `block-network`, takes none. `go_test`, `go_test_part`, `harness_test`, `step_test`, `job_steps_test`, `bun_test` and `bun_script_test` all do so, and neither `.bazelrc` nor a leg's Bazel flags pass them to a test, so a target whose result may be reused reads none.

The BEP artifact retains reused logs but records their provenance in `test-results.jsonl`.
Only results with neither `cachedLocally` nor `executionInfo.cachedRemotely` become this run's Go execution events.
A Go result is a `go_test`'s, or that of a public shell, `service_test` or `timed_service_test` wrapper whose data holds a ci-inner `go_test`; the leg's `go-tests` file lists those labels (`.github/scripts/ci-leg.sh`, `go_tests`), and a shell `service_test`, which holds none, is not among them.
The CPU wrapper is not executed on a cache hit, and its old CPU evidence is not replayed.
`docs/testing/which-tests-a-ci-job-ran.md` explains the distinction.
A reused result keeps its undeclared outputs: on a local hit and on a disk-cache hit in a new output base, Bazel 8.9.0 lists `test.outputs/<file>` among the result's `testActionOutput` and writes it under the target's testlogs directory, so the pack targets' tarballs are under `test.outputs` whether the result ran or was reused.

### The sandbox

Each CI job that builds or tests runs Bazel's sandboxed actions under linux-sandbox: `.github/actions/setup-bazel` allows the unprivileged user namespaces it needs, which Ubuntu 24.04's AppArmor refuses until `kernel.apparmor_restrict_unprivileged_userns=0`, and once it has one it adds the option lines of its `sandbox.bazelrc` to `~/.bazelrc` (`build --spawn_strategy=worker,linux-sandbox,local` and the socket blocks below).
Each Bazel command a later step of the job runs reads `~/.bazelrc`, since none passes `--nohome_rc` or `--ignore_all_rc_files`: a leg's tests and builds, `bazel run` steps, `.github/scripts/ci-targets/targets.py`'s queries, and bazel-diff's `info`, `query` and `mod` in `.github/scripts/ci-targets/impacted.sh`'s worktree of the base commit.
The base commit's commands read the lines harmlessly: a Bazel over any tree accepts plain options, and those commands run no sandboxed action (the case `test_base_hashes_with_head_home_rc_and_refuses_an_undefined_config` of `.github/scripts/ci-targets/targets.test.sh` hashes, through `impacted.sh`, a base that defines none of the head's lines under the job's home rc).
They are plain option lines, not a config of the checkout's `.bazelrc`, for two readers: a developer runs `--config=ci` too (`docs/testing/running-tests-with-bazel.md`), on machines with no linux-sandbox, where the pin would stop every command at its start; and a CI job runs Bazel over older trees too (`impacted.sh`'s hashing of its base, an older commit's build), whose `.bazelrc` defines no config of this change, and a `--config` that names an undefined config stops Bazel there.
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
Both are tagged `external`, since what they observe is the runner, which no key holds, and `manual`, so that no wildcard of `bazel test` runs them on a machine whose Bazel runs no linux-sandbox, where they fail with nothing wrong.
CI's selection, a query of `tests(//...)`, keeps manual tests (`.github/scripts/ci-targets/targets.test.sh` selects an independent manual test on the scheduled full route), so a test leg runs both on every merge group and daily run, and on a pull request whose change reaches them.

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
The `targets` job and the test jobs of ci.yaml pass the seven cache secrets by name to their setup-bazel steps, never `inherit`, and grant `id-token: write`, the scope the pinned AWS credential action needs to assume the S3 role with the job's OIDC token.
A fork's run gets no secret, and a job with an empty cache input starts no cache: either runs its requested targets uncached.
So does each call that passes no secret: docs-pages.yaml's call of docs-site.yaml, dispatch-browser-nightly.yaml's of dispatch-browser.yaml and release.yaml's of worker-image.yaml, whose files declare no secret.
No list of refs narrows the cache: `deploy/aws/ci-cache/Pulumi.yaml` lets every OIDC subject of this repository assume the S3 role from `ci.yaml` and from the called workflows docs-site, dispatch-browser and worker-image, and the one R2 key serves every run that receives it.
Its trust still lists the retired `cache-upload.yaml` at `refs/heads/main`; removing the artifact uploader does not change that policy.
Changing that source does not apply the IAM policy; the owner applies it separately, and until the role's trust admits a workflow, the sign-in of each of its jobs is refused.
A sign-in that does not succeed fails setup; a job that uses R2 signs in to nothing.
Setup reports `remote-cache=true` only after bazel-remote starts.

The credential action sets `output-env-credentials: false`.
The bucket's credentials reach only setup-bazel's own steps and bazel-remote's environment, never its command line, `$GITHUB_ENV` or a Bazel command: the S3 session reaches the step that starts bazel-remote, and the R2 key reaches that step and the cache decision; a later process of the job that runs as the same user can read bazel-remote's environment.
The S3 session lasts 3600 seconds (`role-duration-seconds`, the role's maximum) and bazel-remote does not renew it, so in a job that runs longer, the cache's lookups fail and their actions run on the runner, and its uploads fail, which the drain counts.
`.github/scripts/ci-leg.sh` removes `ACTIONS_ID_TOKEN_REQUEST_TOKEN` and `ACTIONS_ID_TOKEN_REQUEST_URL` from its shell before any Bazel command of a leg, since the build events it writes, which the job uploads, record the client environment.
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
If that download fails, `AbstractActionInputPrefetcher` reports the input lost and `AbstractSpawnStrategy` throws `LostInputsExecException`.
With `--rewind_lost_inputs`, one of the `build:ci` lines of `.bazelrc`, Bazel runs the actions that make the lost input again inside the same command and goes on; without it, the command fails with "Unexpected lost inputs (pass --rewind_lost_inputs to enable recovery)" (failure code `LOST_INPUT_REWINDING_DISABLED`, exit 1), and every test it had not yet run goes unjudged.
Run 49183301731 failed that way in five of its seven legs, on the GoLink of infra's host, render and pulumilive tests, which read the Pulumi AWS and GCP SDKs' archives (`ec2.a`, 721,691,088 bytes, and `compute.a`, 315,842,090 bytes), and on daemon_group1_test's link.
A command Bazel restarts after a lost input (`--experimental_remote_cache_eviction_retries`, 5 by default) opens `--build_event_json_file` anew on each attempt, truncating it (Bazel 8.9.0's `BuildEventServiceModule`, `Files.newOutputStream`, and the retry loop of `BlazeCommandDispatcher.exec`), so a test that failed before the restart would leave no trace in the BEP the verdict reads.
So a test leg's ordinary run sets that to 0: rewinding recovers the input inside the one command, and the BEP holds every result of the run.
A loss that rewinding cannot recover (`--experimental_max_repeated_lost_inputs`, 20 by default) still fails the command, and the verdict reads which tests it left unjudged.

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
The four Bazel entries come to about 2.1 GB ([The cache footprint on main and the storage limit](#the-cache-footprint-on-main-and-the-storage-limit)), and a job restores one or two of them.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
The following is the recorded footprint before the graph-only job cut, not the current workflow's total:

- The non-Bazel families measured before the graph-only job cut came to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`).
  The largest were `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (`ci-caches.yaml`, 1.8 to 2.9 GB each).

- Bazel's two families, the repository cache and [the repo contents cache](#the-repo-contents-cache), come to about 2.1 GB: a repository cache entry for each OS and architecture (about 280 MB each) and a repo contents entry for each (about 760 MB each), since ci.yaml's test legs restore the contents on both platforms; the four entries a fill of `ci-caches.yaml` saves.
  One repository cache for each job, in place of one for each OS and architecture, would add about 38 GB.
  Builds and test results are in the remote cache in S3, outside this limit.

- So `main` holds about 20.7 GB that runs read.

That leaves no steady 29.3 GB of free room:

- A push to `main` saves its new entries before the old ones go: the Go jobs save about 8.9 GB and the Bazel legs about 2.1 GB, and `refill-superseded` and `bazel-superseded` delete the entries they replace only after every job of their fill has ended.
  When the two refills overlap, the total peaks at about 31.7 GB.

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

go-envoy-darwin-vet adds one entry of about 0.77 GB (774,511,255 bytes in scratch run 49633076529), and two for the minutes between a fill's save and refill-superseded's delete ([the family](#what-the-go-envoy-darwin-vet-fill-builds)).
On 2026-12-15 at 19:44:30Z the repository held 40,671,978,649 bytes in 549 entries (`gh api repos/cybermonklabs/legion/actions/cache/usage`), main's last entry of the deleted job's family (1,012,960,314 bytes) among them, which refill-superseded deletes after the first fill: with the new entry in its place that reading is about 40.43 GB, 9.6 GB under the 50 GB limit, and past the limit GitHub evicts first the entries read least recently, as above.

## The prepush strace recorder

`prepush-strace` fills the exact recorder key restored by [the install-strace action](../actions/install-strace/action.yml).
It runs on `ubuntu-24.04`, like its consumers, the `test-x86_64` legs of ci.yaml.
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
It compiles with `CFLAGS=-O2` and no `-g`: debug info would record the run's random build directory and the build-id would hash it, so each cold leg would build a binary of its own, and that binary's hash is in the key of every test those legs run, through `LEGION_RUNNER_TOOLS` ([the daemon-go notes](ci-job-daemon-go.md#why-the-push-recorder-is-built-before-bazel-setup)).
Two builds of one recipe into different directories on one platform give one SHA-256; the hosted proofs' `recorders` step checks it.
See [the recorder guide](../../docs/testing/prepush-strace-recorder.md).

The fill runs once per main push and once per non-Bazel dispatch on main.
The cleanup runs at most once per fill, only when the fill saves a missing key.
Cold: 48 s build, 49 s step (run 49158445475, job 151222215157). The warm restore and `--check` are unmeasured until `main`'s fill saves the key.
The net hosted runner bill is $0/day for these standard public-repository runners.
That does not make their runner minutes free in a gross-cost comparison.

