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
the push's own fill resolves the release before it, and the merge groups and trains after the
tag ask the release-comparison targets for the new one. So that workflow's release_publish job, once it has
tagged a release, dispatches ci-caches.yaml on main with `only: dispatch-builds`, which runs the
dispatch-builds jobs and the prepush-strace lookup alone: every other job's `if:` leaves that run out,
since a release changes none of their keys. A release changes no prepush-strace key either: that job
shares the Dispatch build jobs' condition, so the run spends one exact-key lookup on it and builds only
when main's entry is gone.

A dispatch with `only: bazel` runs the Bazel fill alone: the bazel-platforms, bazel-repository and bazel-superseded jobs, which save only the Bazel repository cache.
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

The Go families are keyed on the runner's OS and architecture and the Go version the family's
module installs; go-envoy-infra also keys on the hash of its module files. A family's readers are
the jobs that restore it. This command prints each `actions/cache/restore` step of go-envoy-test,
and the fill's save, whose key ends in `${{ github.sha }}`:
`git grep -n 'key: go-envoy-test-${{ runner.os' -- .github/workflows .github/actions`.
The step's name or the comment above it says what of its job reads the entry, and a YAML alias of
such a step (`*restore-go-envoy-test`) restores it in another job of the same file. This note
keeps no list of them.

A job restores a family only where its own host go reads one: a run step's go build, run, test or
vet, or a Bazel test that runs the host go outside the sandbox (setup-bazel's `export-go-env`), as
the test-arm64 legs' api_census_test, supervise_table_pins_test and the daemon's
textcheck_go_list_test do. Bazel compiles a job's own Go tests with its own Go SDK and reads no
family, and a test that runs the declared Go SDK (`tools = ["go"]`, bazel/tools/with-tools.sh)
reads none either: its GOCACHE and GOMODCACHE are its own, under `$TEST_TMPDIR`. The
test-x86_64 legs' tests of the plugin pack and of Envoy's shell harnesses read none:
daemon_plugin_pack_test runs the declared Oh My Pi, Bun and jq, and tar, in the sandbox, and no go;
the harnesses' harness_test targets hold no go_test, and those whose harness names go put a
stand-in go on PATH.

The key carries `runner.arch` because Go's build cache holds the objects of the architecture that
compiled them: an entry an x86_64 runner filled gives an arm64 job its modules and none of its
objects. So a family is filled on the architectures its readers run on, which the `runs-on` of its
fill job in ci-caches.yaml names, and a leg builds what that runner's readers build, which the
family's own section below says.

One Go setup per leg: the fill job's setup-go reads the go.mod of the module its family keys on
(`go-version-file`).

A fill's restore asks for the readers' key, with that key and a `-` as its restore-keys. GitHub
matches the key itself as a prefix too, so an entry of another Go version is restored only when
that version's text starts with this one's (go1.27.30 for go1.27.3), and Go keys every object of
its build cache on the toolchain that compiled it, so such an entry costs only its download. No
entry carries the readers' key itself, so GitHub's matching gives a reader the newest entry whose
key starts with it: the last fill's.

## Which legs restore the host Go caches

A test leg of ci.yaml restores go-daemon, go-envoy-test and go-envoy-race (go-envoy-race on test-arm64 alone), go-envoy-infra and go-envoy-darwin-vet only where `ci-leg.sh restores` writes `host-go=true`: the part holds a label and the leg's ordinary run executes more than its fast tests, which is every route but `pull_request`.
A pull request's ordinary run passes `--test_timeout_filters=short,moderate --test_tag_filters=-external` (`ci-leg.sh`'s `fast_only`), and every test that runs the job's host go over the job's module cache is external: it runs in the checkout (`no-sandbox`, as api_census_test and the forced-order targets do) or fetches modules (`requires-network`), and the test macros add `external` to a `requires-network` test and to a `no-sandbox` or `local` one that is not `cacheable` (`bazel/sh/defs.bzl`).
So no test on a pull request reads the module cache.
Three sandboxed tests that a pull request can run (moderate, not external, all under `.github/scripts`) run the host go over the job's build cache: go_build_tags_test, go_name_lists_test and part of check_go_work_sum_test.
On a pull request they find it empty and compile the standard-library objects they need, which costs time only, and only when a change reaches one of them (the remote cache serves their results otherwise).
Each test run twice on 4 CPUs of a dev box on 2026-12-20, first over an empty build cache and then over the one the first run left (go1.27.3), took this much more CPU cold: go_build_tags_test 26 s (88 s against 62 s, 980 cache files), go_name_lists_test 5 s (333 s against 329 s, 9 files, within the box's noise), check_go_work_sum_test none (61 s both, 3 files).
That is an upper bound for a leg: the warm run reused all the test had compiled, which a restored entry need not hold.

test-x86_64's buildx builder (`docker/setup-buildx-action`) starts on the same rule, on `restores`' `buildx`: each image it builds is a test whose timeout is long or eternal (worker_image, smoke_image, heldport_image, merge_window_image, intake_receiver_image_amd64), which the same filters leave out, or prepare's build for a reader of the listener image, which targets.py's `pull_request` route leaves out of every part.
Its step took 10 s at the median and 13 s at p90 of the 15 test-x86_64 pull request legs below.

What a skipped restore changes is speed alone, never a key or a result.
The tests see the caches through `GOCACHE` and `GOMODCACHE` (`.bazelrc`'s `test:ci --test_env` lines), whose values setup-bazel's `export-go-env` reads from `go env` (with `GOROOT`) and which name the same paths with or without a restore; `GOPATH` is a bare `--test_env` that the job leaves unset.
`LEGION_RUNNER_TOOLS` hashes the `go` and `gofmt` that setup-bazel's `host-go` puts on PATH (Bazel's Go SDK, [a Bazel job's host go](#a-bazel-jobs-host-go-is-bazels-go-sdk)), outside both caches, and every leg that sets up still runs that step.
Go keys each build cache entry by its inputs, and setup-bazel makes `GOCACHE` and `GOMODCACHE` writable paths of the sandbox, so a test whose host go finds an empty build cache compiles what a restore would have given it and gets the same result.

In the pull request legs read on 2026-12-20 (the 12 test-arm64 and 15 test-x86_64 legs of run 50631154220, the one run among the last 30 completed ci.yaml runs of the `pull_request` event whose test legs set up; its selection placed external tests in parts, which #10768's selection no longer does), those restores took these times of each leg's setup:

| Leg | Restores skipped | Their time, from the steps' logs |
| --- | --- | --- |
| test-x86_64 | go-daemon (1,414 MB), go-envoy-test (1,210 MB) | 47 s and 40 s in job 156230780448; the step's p50 was 39 s |
| test-arm64 | go-daemon (777 MB), go-envoy-test (685 MB), go-envoy-race (535 MB) | 19 s, 33 s and 24 s in job 156230780400 |

Per leg, those restores and the chmods between them (with buildx on test-x86_64) came to 96 s at the median of the 15 test-x86_64 legs (64 to 109 s) and 60 s at the median of the 12 test-arm64 legs (47 to 80 s, in two groups: six legs 47 to 49 s and six 71 to 80 s).
Leg 4 of test-arm64 also restored go-envoy-infra (24 s and a 1 s chmod), which counted in raises that leg's total to 74 s and the median to 72.5 s; on #10768's selection no pull request part holds go-envoy-infra's readers, so that restore was already gone and this change saves none of it.

Each restore spends most of its time extracting, not downloading: go-daemon's 1,414 MB downloaded in 6 s and extracted in 41 s on test-x86_64.
The elan restore stays on a pull request's test-arm64 legs, though its readers (`airlock_model`, `formal_model_airlock`) are external too: install-elan installs nothing where the restored home holds `bin/elan`, the elan key names only the Lean toolchain, so the restored elan can differ from the `elan` row, and `lake` on PATH is in `LEGION_RUNNER_TOOLS`, which every test's key holds.
The other setup steps of a pull request's leg stay for the same reason or because its fast tests read them: each step that puts a program on PATH (setup-bazel's host go, setup-bun, setup-node, jj, zsh, changie, crane, elan, the model tools, tmux, helm, pulumi, strace) and the locale step change `LEGION_RUNNER_TOOLS`, so leaving one out would give every pull request test a key no merge group writes; setup-bazel's repository cache serves the analysis every Bazel command makes, which the remote cache does not serve; the test images serve the `requires-docker` tests, which are cacheable and run on a pull request.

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

go-daemon keys on packages/daemon/go.mod's Go, the module every job that restores it sets Go up
from ([its readers](#the-go-families-their-readers-and-their-runners)). One leg per runner,
because the key carries the runner's architecture. Each push fills it again from its newest
entry (.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family).

Both legs build the vet behind the e2e tag (`go vet -tags e2e ./...`), the build the readers'
host-go tests load the daemon module against. The darwin vet is left out: its darwin
objects, about 1.65 GB of build cache on a devbox, would ride in an entry every reader downloads.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
The fill's x86_64 leg also builds the test binary of every package (`go test -c -o /dev/null ./...`)
and the race build of five packages, whose objects are cache entries of their own: internal/daemon,
internal/intake, internal/launcher, internal/sessionproxy and internal/shimwire. They were the
builds of the daemon-go job, which the graph-only CI deleted: the daemon's tests are Bazel targets
now, whose objects Bazel's own caches hold. The race build's host-go reader is
`forced_order_daemon_test` in ci.yaml's test-x86_64 legs: forced-order.sh runs
`go test -tags odatrace -race ./internal/testnats/` in the daemon module, in a copy of go.work
with absolute `use` paths and nats-server replaced by a hooked copy in a new temporary directory.
`forced_order_intake_test` uses the declared Go tool and caches of its own.
forced-order.sh builds with `-trimpath`, which every compile's key holds
(cmd/go/internal/work/exec.go, `trimpath`).
The hooked copy's files differ from the module's, so nats-server's packages and the packages that import
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
The fill's x86_64 leg builds the test binary of every package (`go test -c -o /dev/null ./...`)
and the race build of five packages, whose objects are cache entries of their own. Those five are
the packages of the `daemon-go/race` unit (internal/intake, internal/launcher,
internal/sessionproxy and internal/shimwire) and of the
`daemon-go/race-daemon` unit (internal/daemon). Those units are Bazel runs under `--config=race`,
whose objects Bazel's own caches hold, so the race build's one host-go reader is daemon-go's
forced-order targets (`forced_order_daemon_test` and `forced_order_daemon_v2_15_1_test`, in its
`legs` unit): forced-order.sh runs `go test -tags odatrace -race ./internal/testnats/` in the
daemon module, in a copy of go.work with absolute `use` paths and nats-server replaced by a hooked
copy in a new temporary directory. Go keys a compile on the package's directory
(cmd/go/internal/work/exec.go, `dir %s`), so nats-server's packages and the packages that import
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
holds waits for a measurement on a runner, so the fill stays the five packages' race build.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
holds waits for a measurement on a runner, so the fill stays the five packages' race build.
In the measured `v2.15.3` run, which raised four modules to the releases nats-server v2.15.3's go.mod
requires, 11 of the 37 packages (those in or importing the raised modules) compiled again in that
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
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

## What the go-envoy fill builds, and why it runs no vet

go-envoy keys on packages/envoy/go.mod's Go, the module every job that restores it sets Go up from
([its readers](#the-go-families-their-readers-and-their-runners)). Each push fills it again from
its newest entry (.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family).
One leg per runner its readers run on.

The envoy job builds the listener, the in-process NATS server's natsd and fixturebuckets, which
provisions that server with the buckets a listener copies. An `-o` ending in a separator names a
directory, as packages/envoy-client/test/envoy-stack.ts's build does, so the three main packages
build in one command. `//packages/envoy/scripts:e2e_local` uses Bazel-built binaries instead
(:e2e_local_binaries), as the test-arm64 leg's Bazel stack tests use
//packages/envoy:envoy_stack_binaries.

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
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
listener, natsd and fixturebuckets as the envoy job does, starts the test binary of every
package on x86_64 and builds every package on arm64, and saves. Its entry holds go-envoy's
objects too, built in that job on its own entry: the pi-legion suite of the test-x86_64 legs
builds the listener and the Dispatch server with the host go, and the browser lane's jobs that
restore this family
build commands of the same module. In one job with the envoy fill, this restore unpacked over that
fill's build and needed the module cache made writable first.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
listener, natsd and fixturebuckets as the envoy job does and starts the test binary of every
package, and saves. Its entry holds go-envoy's objects too, built in that job on its own entry:
envoy-go's tests build the listener and natsd, and the browser lane's jobs that restore this family
build commands of the same module. In one job with the envoy fill, this restore unpacked over that
fill's build and needed the module cache made writable first.
=======
listener, natsd and fixturebuckets as the envoy job does and starts the test binary of every
package, and saves. Its entry holds go-envoy's objects too, built in that job on its own entry:
envoy-go's tests build the listener, natsd and fixturebuckets, and the browser lane's jobs that
restore this family build commands of the same module. In one job with the envoy fill, this
restore unpacked over that fill's build and needed the module cache made writable first.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

## The go-envoy-race family

go-envoy-race holds the race test binary of a package its readers build under -race.
The envoy-race job fills it on ubuntu-24.04-arm on every push to main.
ci.yaml's test-arm64 legs restore it, but no forced-order target reads it: each builds on the declared Go tool with caches of its own, and the LoadLastSeq fault targets' binaries are built without `-race` by a Bazel action (`hooked_test_binaries`).
Bazel's own caches hold the objects of the targets Bazel builds. The connection sizing program
that every leg's `.github/scripts/pg-connection-ceiling.sh` reads is one of them: the script runs
`bazel run --config=ci //packages/envoy/internal/dispatch/store/cmd/connections`, which the remote
cache serves. Before, it ran `go run` of that program, so the fill built the program too, and on a
test-x86_64 leg, which restores no go-envoy-race, that run read go-daemon and go-envoy-test: with
neither restored it built in 74 s (106 s of CPU, Go 1.27.3, empty build and module caches) on four
CPUs of a dev box, against 2 s on a warm leg.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
`forced_order_test` and `forced_order_v2_10_29_test` run forced-order.sh's `go test -tags odatrace
-race` on `./internal/testnats/hooktest/` and `./internal/testnats/hooktest/skiponly/`, and on
`./internal/testnats/hooktest/` and `./consumernames/`, against a hooked copy of nats-server in a
new temporary directory, on the declared Go tool with caches of their own.
forced-order.sh builds with `-trimpath`, which every compile's key holds
(cmd/go/internal/work/exec.go, `trimpath`).
The hooked copy's files differ from the module's, so nats-server's packages and the packages that
import one cannot share an entry with a build of the checkout: they compile in each run, whatever
the fill built.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
`envoy-go-race-docs` keeps its native `go test -race` run and reads this entry's race objects and modules.
The other race lanes use Bazel under `--config=race`, whose objects Bazel's caches hold.
Every leg's native sizing step also reads the sizing program's objects and modules.
The `forced-order` unit of `envoy-go-race`
(`forced_order_test`, `forced_order_linked_test`, `forced_order_v2_15_1_test` and
`forced_order_v2_10_29_test`) reads the race standard library, reusable objects from the fill's
race build, and their vet facts: forced-order.sh runs `go test -tags odatrace -race` on
`./internal/testnats/hooktest/`, `./internal/testnats/hooktest/skiponly/` (in `forced_order_test`),
`./internal/bus/`, `./consumernames/`, `./cmd/listener/` and `./internal/dispatch/legion/`, against a hooked copy of nats-server in a new temporary directory.
That `go test` is the one host-go race reader of this family, as it is of go-daemon's race build
(#what-the-go-daemon-fill-builds-on-each-leg). Go keys a compile on the package's directory
(cmd/go/internal/work/exec.go, `dir %s`), so nats-server's packages and the packages that import
one cannot share an entry with a build of the checkout: they compile in each run, whatever the
fill built.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

The entry's size, measured when the fill built a broader package list than its readers name:
1.52 GB of build cache and 1.03 GB of module cache on disk, 327 MB and, without the module zips
the fill deletes, 129 MB compressed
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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
The forced-order targets compile a hooked copy of nats-server under `-tags odatrace -race`.
This entry gives the host-go targets the race standard library, modules, and reusable objects and vet facts for unchanged dependencies shared with the fill.

What the fill builds. The race test binary of consumernames, with `go test -count=1 -race -run
'^$'`. hooktest and hooktest/skiponly hold odatrace test files alone, so outside forced-order.sh
they have no test binary. What the readers share with the checkout is each package of their
`go list -race -tags odatrace -deps -test` that neither belongs to nats-server nor imports it and
has the same files without the tag: 268 packages, the standard library included. consumernames'
race build compiles 266 of them, in 283 packages; the other two are hooktest and skiponly
themselves, which no build of the checkout compiles as the readers do. Until
`forced_order_linked_test` took the declared Go, the fill also built the race test binaries of
internal/bus, cmd/listener, internal/dispatch/legion and internal/topology, which that target
named: 1,342 packages, which compiled the same 266. Measured with Go 1.27.3 on linux/amd64, not
on the arm64 runner.

The readers' own runs agree. In a 7-CPU linux/amd64 build Job (2026-12-21), each fill ran from an
empty build cache, and then forced-order.sh ran the two readers' packages with `-timeout 20s`
(v2.10.29 on hooktest and consumernames, then hooktest and skiponly), counting the files each run
added to the build cache. On an empty cache they added 2,533 and 184. After the five-package fill
(574 s, 1,622 MiB) they added 144 and 169; after the consumernames fill (112 s, 226 MiB) they
added the same 144 and 169.

The analysis and measurements below predate the graph-only job cut and the declared Go of
`forced_order_linked_test`; they are of the package lists the fill then built.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
The four targets of `envoy-go-race`'s `forced-order` unit compile a hooked copy of nats-server under `-tags odatrace -race`.
This entry gives them the race standard library, modules, and reusable objects and vet facts for unchanged dependencies shared with the fill.
The linked target also compiles `./internal/dispatch/legion/`, and the linked and v2.15.3 targets compile `./internal/bus/` and `./consumernames/`; their full closure is not covered by the hooktest and cmd/listener measurement below.
=======
The four targets of `envoy-go-race`'s `forced-order` unit compile a hooked copy of nats-server under `-tags odatrace -race`.
This entry gives them the race standard library, modules, and reusable objects and vet facts for unchanged dependencies shared with the fill.
The linked target also compiles `./internal/dispatch/legion/`, and the linked and v2.15.1 targets compile `./internal/bus/` and `./consumernames/`; their full closure is not covered by the hooktest and cmd/listener measurement below.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
For hooktest and cmd/listener, `go list -race -tags odatrace -deps -test` found 638 shared packages outside the standard library, 899 with it, excluding test variants and packages belonging to or importing nats-server.
Those runs compiled the hooked copy and what imports it each time (22 build actions for the linked-server run).

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
Why `go test` and not `go build`. A fill of only the 899 packages hooktest's and cmd/listener's
forced-order builds share with the checkout, `go build -race -tags odatrace -o /dev/null`, was run
in a 2-CPU pod from an empty cache as a trial: it took 166 s and left 736 MiB of build cache.
`go build` writes no vet facts, which a `go test` leaves for the packages it compiles and their
dependencies. The linked-server run of forced-order.sh on that cache (`go test -list` of hooktest
and cmd/listener, as the script builds them) found 898 build actions cached and ran 22, then ran
916 vet actions, 896 of them on packages the trial had compiled, 39.1 s of command CPU; the daemon
module's run (see #what-the-go-daemon-fill-builds-on-each-leg) ran 258 such vet actions, 9.1 s.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
=======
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
an entry holds waits for a measurement on a runner, so the fill stays the lane's race build.
In the measured `v2.15.3` run, 35 of the 638 packages (those in or importing the four modules v2.15.3
raised) compiled again in that run whichever fill.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

Measured at 61f720e0f08 on a linux/amd64 devbox with `GOMAXPROCS=8`, not a runner, each fill from an empty build cache.
The broader list took 332 s and left 2,986 MB of build cache in 3,697 output files; the readers' list took 279 s and left 2,188 MB in 3,437.
After each, forced-order.sh's run of `forced_order_linked_test`'s six packages (with `-timeout 20s`, which cut its tests short) wrote 88 and 87 new output files, against 3,085 on an empty cache.
The stale-bound test's race build of internal/session and the sizing program's `go run` (which the fill then also built) wrote none after either fill; on the empty cache, after that forced-order run, they wrote 29 and 371.
With internal/session planted out of the readers' list, that race build wrote 6, so the count sees a package the fill leaves out.
Not measured: the entry's size and the fill's time on a runner, which the first fill on main after this change prints (`go-cache-working-set.sh end`).

## Why the go-envoy-test fill starts each test binary

The x86_64 leg builds and starts each test binary of the envoy module with `go test -count=1 -run '^$' ./...`; the arm64 leg builds none ([why](#why-the-arm64-go-envoy-test-fill-builds-no-test-binary)).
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
The fill makes no natslive build: the natslive targets are `go_tagged_test` targets, whose test binaries Bazel's caches hold, and no reader's host go builds under that tag (cmdtest's builds in those tests pass none).
`-count=1` keeps the fill from saving test results, as every reader passes it too.

Who reads what.
The test legs read this fill's package objects and modules through the targets that run the host go in the checkout, with the `GOCACHE` and `GOMODCACHE` that `.bazelrc`'s `test:ci --test_env` passes them.
In test-x86_64 they are, one a line ([test-x86_64](ci-job-test-x86_64.md#why-the-legs-restore-go-envoy-test-after-go-daemon)):

- docs/site's build
- pack_envoy_binaries
- smoke_test
- the builds of the pi-legion suite
- the two-build wrappers

The moved suites run as Bazel targets, whose test binaries Bazel's own caches hold; a target that invokes the host go still needs the package objects and modules of that nested build.
A target that runs the declared Go SDK (`tools = ["go"]`, bazel/tools/with-tools.sh) reads none of this entry, since its caches are its own under `$TEST_TMPDIR`, so the fill builds none of these, one a line:

- cmd/cipher's agent-secrets builds (cipher_modules_test)
- the counted coverage builds of internal/dispatch/api, specform and pmdoc
- the envoy module's gofmt targets
- the envoy module's tag vets (`go_vet_cipher_no_github` and its siblings, `go_vet_moto_cipher`, `go_vet_modellive_agentloop`)
- the envoy module's textcheck targets

Why the fill stays this broad.
A fill of only what the readers above are known to read, a `go build -buildvcs=false -o /dev/null` of the 1,364 packages with Go files that `go list -deps -test ./...` names, test variants and test mains left out (290 of the standard library, 1,043 outside it and 31 `main`), then `go test -count=1 -run '^$'` of the five packages the database skip counter's harness ran then (internal/cipher/api, cmd/cipherd, internal/dispatch/api, internal/fold and internal/holdrecord; that harness is gone), was run in a 2-CPU pod from an empty cache as a trial, and is not what the fill runs: the build took 303 s and the five test binaries 147 s, and left 1,793 MiB of build cache, where the fill's own `go list -deps -test ./...` names 1,988 packages (375 test variants and 246 test mains among them).
The trial's total build time was 450 s.
What the trial leaves out is the compile of every other package's test variant and test main.
The download the smaller entry would save on a runner remains unmeasured.
That smaller plain-fill trial still waits for runner evidence before replacing the broad build on x86_64.
So the x86_64 leg stays one `go test` of every package.

## Why the arm64 go-envoy-test fill builds no test binary

The arm64 leg builds every package of the envoy module once in its plain build, `go build -o /dev/null ./...`, and builds and starts no test binary.
Its readers build commands of the module with the host go and run no `go test` or `go vet` of it.
In the test-arm64 legs they are, one a line:

- callout_check_stack_test's nine commands (`dev-stack.sh --callout`)
- core_natslive_test's Dispatch and listener (cmdtest.BuildCommand)
- gcp_natslive_test's listener (cmdtest.BuildCommand)

readme_guard reads declared builds of its Dispatch servers (packages/envoy/cmd/dispatch-readme-guard/revisions.bzl) and runs no go.
The envoy module's tag vets, which vetted each package with its tests and so read its test variant, run the declared Go SDK now.
A plain build compiles each package those commands import, and each command's main package, as the commands build them: cgo on, no `-trimpath`, no tag.
Measured at 61f720e0f08 on a linux/amd64 devbox with `GOMAXPROCS=8`, not a runner, from an empty build cache: `go build -o /dev/null ./...` took 192 s and left 1,732 MB of build cache.
After it, each reader's build, run as the reader runs it, compiled its own main packages and no other package: 6 for dev-stack.sh's one `go build` of the nine (natsd, fixturebuckets and the listener were built before it), and 1 for each other command.
The `go test -count=1 -run '^$' ./...` the arm64 leg ran before, measured the same way from another empty cache, left 3,890 MB; after it dev-stack.sh's build, run first this time, compiled its nine main packages and no other package, since a `go test` compiles a command's package only as its test variant.
Its 825 s ran beside other work on the devbox and is not comparable with the 192 s.
Not measured: the arm64 entry's size and the leg's time on a runner, which the first fill on main after this change prints (`go-cache-working-set.sh end`).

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
closure (#the-go-envoy-race-family): each package that changed since compiles again.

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
restored, which setup-bazel's export-go-env hands it: go-daemon, then go-envoy-test, and
go-envoy-infra as well where the part held a test of the infra module. go-daemon and
go-envoy-test hold no darwin object. go-envoy-infra's fill then ran the infra module's darwin vet
on both runners, so that entry held the darwin standard library and the darwin objects of the
packages the two modules share; its x86_64 entry holds none now
(#the-go-envoy-infra-fill-and-the-hash-in-its-key). The three legs measured on that cache
restored no go-envoy-infra, so each set compiled every package of its darwin build: 545.8 s with
the two sets (run 49611523548, job 152793902218), 572.3 s and 643.3 s with main's eleven (run
49611481386, job 152787036605; run 49615939433, job 152808863833).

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
which the forced-order targets run in ci.yaml's test legs, the daemon module's over go-daemon and
the envoy module's over go-envoy-race. The script took nats-server's tree from
`go mod download -json`, which fetches the zip whenever the cache holds none
(cmd/go/internal/modcmd/download.go calls DownloadZip), so on an entry without zips it would have
fetched that zip on every run. The script now reads the tree's directory from `go list -m -json`,
which fetches nothing, and keeps `go mod download` for a version no cache holds (its -server
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
2.10.29 runs). So every fill that saves a module cache deletes its
zips before the save: a fill that runs the begin command of .github/scripts/go-cache-working-set.sh
runs its end command, which does it, and the go-envoy-infra fill, which builds from nothing and
runs no begin, runs its zips command alone. A fill whose save holds only a build cache directory of
its own, as go-envoy-darwin-vet's does, runs end too, on the entry it restores for its module cache,
so the zips it deletes are in no entry and the delete changes nothing it saves.
A job that does need a zip downloads it again, as it downloads a module the entry never held.
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
2.15.3 and -server 2.10.29 runs). So every fill that saves a module cache deletes its
zips before the save: the end command of .github/scripts/go-cache-working-set.sh does it
for go-daemon, go-notices, go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race and
go-browser-binaries, and its zips command alone for go-envoy-infra, which builds from nothing and
runs no begin. The go-envoy-darwin-vet fill runs end too, on the go-envoy entry it restores for its
module cache; its save holds only its own darwin build cache directory, so the zips it deletes
are in no entry and the delete changes nothing it saves. A job that does need a zip downloads it
again, as it downloads a module the entry never held.
=======
2.15.1 and -server 2.10.29 runs). So every fill that saves a module cache deletes its
zips before the save: the end command of .github/scripts/go-cache-working-set.sh does it
for go-daemon, go-notices, go-envoy, go-envoy-test, go-envoy-smoke, go-envoy-race and
go-browser-binaries, and its zips command alone for go-envoy-infra, which builds from nothing and
runs no begin. The go-envoy-darwin-vet fill runs end too, on the go-envoy entry it restores for its
module cache; its save holds only its own darwin build cache directory, so the zips it deletes
are in no entry and the delete changes nothing it saves. A job that does need a zip downloads it
again, as it downloads a module the entry never held.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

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

The entries ci-caches.yaml fills outside the Go families include the elan home the test-arm64 legs
restore, keyed on the model's Lean toolchain pin, and the earlier Dispatch builds that the
release-comparison targets use, each keyed on a release commit and the build script's hash.
The prepush strace recorder (`prepush-strace`) is described in [The prepush strace recorder](#the-prepush-strace-recorder).
The Bazel repository cache is described in [The Bazel caches](#the-bazel-caches).

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: dispatch-browser.yaml's
shard and alone jobs run in the image this repository builds, which carries both, and
check-workflow-files.sh rule 14 refuses a save whose restore no job makes.

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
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
of a 721 MB entry (it was 3.18 GB, and 6 min 37 s of untar, in job 138563907113, before the fills
stopped saving module zips).

The family starts with no module cache, so its builds download only the 106 modules this closure
reads, and the fill deletes their zips as every fill does
(.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips). A fill from nothing with the
zips kept, run 45468247148, saved 523,275,050 B, so an entry is less than that by its zips. It
runs on ubuntu-24.04 alone, the runner the binaries job runs on; from nothing the job took 138 s
in that run, its builds 98 s of it.

=======
## The go-browser-binaries family

What dispatch-browser.yaml's binaries job compiles, and nothing else: the two `CGO_ENABLED=0`
builds (six binaries, natsd, the bus of the alone job's `chromium-bus` leg, and fixturebuckets,
which applies the topology table to that bus, among them) of its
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
of a 721 MB entry (it was 3.18 GB, and 6 min 37 s of untar, in job 138563907113, before the fills
stopped saving module zips).

The family starts with no module cache, so its builds download only the 106 modules this closure
reads, and the fill deletes their zips as every fill does
(.github/ci-notes/ci-caches.md#why-the-fills-delete-the-module-zips). A fill from nothing with the
zips kept, run 45468247148, saved 523,275,050 B, so an entry is less than that by its zips. It
runs on ubuntu-24.04 alone, the runner the binaries job runs on; from nothing the job took 138 s
in that run, its builds 98 s of it.

>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
## What the refill-superseded job deletes, and why it is a job of its own

The entries of each Go family the refill-superseded job's matrix names, that the fills replaced, are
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

The test legs restore go-envoy-infra for the infra module's tests that build with the host go: `//packages/envoy/infra:go_vet_darwin` in the arm64 legs, and `host_pulumilive_test`'s build of an SDK consumer in the x86_64 legs (`TestLiveGoConsumersCanUseTheSDK`), which compiles the Pulumi SDK.
`ci-caches.yaml`'s envoy-infra fill builds that vet on arm64 and the module's test binaries on x86_64.
Without the entry a host-go build of the provider (`plugin_schema`'s, which Bazel builds now, as it builds the live tests' plugin) compiled the SDKs from nothing and passed its 900 s timeout in run 49317923722.
The key is the fill's and `release-envoy-infra.yaml`'s, and the same chmod comes first.
Only a leg whose part holds one of those two tests restores it (`ci-leg.sh restores`).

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

<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
Each leg builds what that runner's readers build with the host go, compiled and not run (.github/scripts/go-envoy-infra-fill-build.sh).
On ubuntu-24.04 it runs release-envoy-infra.yaml's vet with the live-test tags and compiles the test binaries of that workflow's plain `go test ./...`, without running them.
The test-x86_64 leg whose part holds host_pulumilive_test reads that entry for it. The live tests run the provider plugin Bazel built (`pulumi-resource-envoy-infra-live`), and only `TestLiveGoConsumersCanUseTheSDK` runs the host go: its `go build` of a program on the SDK the plugin generates compiles the Pulumi SDK packages that the fill's test binaries compiled.
In scratch run 50465558881 (ubuntu-24.04, the leg's go-daemon and go-envoy-test restores, the plugin and test binary built in caches of their own) that test took 4.8 s with the entry and 31.9 s without it, and the restore took 29 s, so leaving the restore out of the leg saves nothing.
Without the entry, run 49317923722's `test-x86_64 (2)` compiled the Pulumi SDKs from nothing (7.3 GB at the leg's lowest memory), and plugin_schema's host-go build of the same provider passed its 900 s timeout; plugin_schema now reads a provider Bazel built.
On ubuntu-24.04-arm the leg runs the darwin vet as `//packages/envoy/infra:go_vet_darwin` runs it, and the test-arm64 leg whose part holds that vet reads that entry for it.
The fill makes no other build, because no host go reads one.
go_vet_live runs the declared Go SDK with a cache of its own under `$TEST_TMPDIR`, so the arm64 leg makes no linux vet.
The release builds each of its targets under `-trimpath`, which shares no object with a vet, so the x86_64 leg makes no darwin vet.
The release's darwin targets add one module to the module closure of the x86_64 leg's vet and test binaries, github.com/ebitengine/purego v0.10.2 (`go list -deps` of `./cmd/...` for darwin/amd64 and darwin/arm64, against the linux `go list -deps -test -tags pulumilive,natslive ./...`, at 61f720e0f08), and the release downloads that one module.
The moved infra race and live targets are Bazel runs under `--config=race` and `--config=natslive`.
rules_go compiles their `go_test` targets into Bazel's own caches, not into this host-Go entry,
so the fill makes neither of those test builds.
`ci-leg.sh restores` writes go-envoy-infra=true for `//packages/envoy/infra:go_vet_darwin` and `//packages/envoy/infra/host:host_pulumilive_test` alone, and only where it writes host-go=true ([which legs restore the host Go caches](#which-legs-restore-the-host-go-caches)), so a leg whose part holds only other tests of the infra module downloads none of the entry: they are Bazel go_tests, tests on the declared Go SDK (go_vet_live) or on a provider Bazel built (plugin_schema), or host-go builds of the envoy module's commands (core_natslive_test, gcp_natslive_test), which go-envoy-test serves.
The entry's size since the fill split its builds by runner is unmeasured; before the split it was 1,167,226,291 bytes on x64 and 1,594,620,716 on arm64 ([the zips table](#why-the-fills-delete-the-module-zips)).
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
What the envoy-infra job builds is what the host go of envoy-infra-build, envoy-infra-go and the
release build builds: the vet with both live-test tags, for linux and for darwin, on both legs, and
on ubuntu-24.04 the test binaries of release-envoy-infra.yaml's plain `go test ./...`, compiled and
not run. envoy-infra-build's race step ("Vet and race-test envoy-infra", `ci-job-envoy-infra-go.yaml`)
and envoy-infra-go's live step are Bazel runs, under `--config=race` and `--config=natslive`.
envoy-infra-hold's writer-hold and runtime-exclusion groups also use Bazel with `--config=race`.
rules_go compiles their `go_test` targets into Bazel's own caches, not into the host go's build
cache this entry holds. The three forced-order profiles in envoy-infra-hold's forced-order leg and
its writer-hold group's 2.15.3 wrapper build with -race on the host go, against module files of their
own, so the fill does not make those builds either. envoy-infra-build's two vet targets and
quoted-path proof read the host-Go entry, as do the host-Go builds made by envoy-infra-go's live tests.
The darwin vet is in the fill because envoy-infra-build's `:go_vet_darwin` target runs it on the
host go, and built cold it takes minutes of that job's 32.
=======
What the envoy-infra job builds is what the host go of envoy-infra-build, envoy-infra-go and the
release build builds: the vet with both live-test tags, for linux and for darwin, on both legs, and
on ubuntu-24.04 the test binaries of release-envoy-infra.yaml's plain `go test ./...`, compiled and
not run. envoy-infra-build's race step ("Vet and race-test envoy-infra", `ci-job-envoy-infra-go.yaml`)
and envoy-infra-go's live step are Bazel runs, under `--config=race` and `--config=natslive`.
envoy-infra-hold's writer-hold and runtime-exclusion groups also use Bazel with `--config=race`.
rules_go compiles their `go_test` targets into Bazel's own caches, not into the host go's build
cache this entry holds. The three forced-order profiles in envoy-infra-hold's forced-order leg and
its writer-hold group's `run_2151_race.sh` (2.15.1) wrapper build with -race on the host go,
against module files of their own, so the fill does not make those builds either.
envoy-infra-build's two vet targets and quoted-path proof read the host-Go entry, as do the
host-Go builds made by envoy-infra-go's live tests.
The darwin vet is in the fill because envoy-infra-build's `:go_vet_darwin` target runs it on the
host go, and built cold it takes minutes of that job's 32.
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551

## What envoy-infra-superseded deletes

The envoy-infra-superseded job deletes the go-envoy-infra entries the envoy-infra fill superseded,
once that fill has saved the new one. A module-file change gives the family a new key, and the entry
under the old key (over a gigabyte before the fill split its builds by runner, unmeasured since)
is then read by no run of this ref: left alone it would hold its space until GitHub drops it
after seven days unread, and over the repository's cache limit GitHub evicts the least recently
used entries, which can be another family's live one. An entry the new one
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

The two-build targets that build an earlier Dispatch build from git history use it beside this
tree: `dispatch_twobuild_newest_release_test` in the `test-x86_64` legs of ci.yaml, the browser
cross-build and multiprocess targets of //packages/dispatch, and the two builders of
//packages/envoy/scripts. The fill resolves `previous` and `first-rollout` through
`packages/envoy/scripts/dispatch-build-prepare.sh resolve`: the newest legion-envoy-v* release in
main's history, and the `FIRST_ROLLOUT_COMMIT` line of `dispatch-build-pins.txt`.
The legs restore those entries; a target with no matching entry builds the requested commit and
saves nothing. ci-caches.yaml's dispatch-builds job fills the entries in main's scope, which every
merge group and train reads. The cacheable two-build targets hold their releases as Bazel
outputs (`//packages/envoy/scripts:dispatch_*_release`) and read none of these entries, so the base
release, the keyed-write rollback build and the rank-first build, which only those targets read,
have no entry here.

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

One release build on a miss took 107 s at the median and 118 s at the 90th percentile in dispatch-two-builds on 2026-11-22.
At most two builds miss in one run.

## What dispatch-builds-superseded deletes

The dispatch-builds-superseded job deletes the entries of the two Dispatch builds this repository
keeps no more, on main, once dispatch-builds has looked its keys up. For each build it keeps main's
entry under the key dispatch-builds found or saved, and every main entry created after it, which a
run that resolved a newer release beside this one saved (a release's dispatch-builds run can overlap
a push's). It deletes the main entries created before it, of an older release or an older script,
and every entry of that build, runner and architecture on any other ref, which only that ref's runs
could read: the entries dispatch-two-builds saved in its runs' own refs before it stopped saving.
That is a retention choice, not a proof that nothing reads them: a run of a branch whose merge base
is older than main's newest release, such as a dispatch of it, still resolves the older release,
misses, and builds it (107 s at the median), as most runs did before. A run that is downloading a
deleted entry at that moment gets a cache miss: actions/cache/restore warns and the job builds the
release, slower but not failed.
Main alone: dispatch-builds saves nothing on another branch. None is deleted unless the kept key is
among main's entries and has the shape dispatch-builds gives it (the build, the runner's OS and
architecture, the script's 64-hex hash, the 40-hex commit), from which the job's delete step takes
the prefix it deletes under; the entries come from GitHub newest first and that step reads every one
of them, so "created before" is GitHub's own order. The safety of envoy-infra-superseded, for the
same reasons (cache-superseded.sh). The two builds are `previous` and `first-rollout`, the shape's
only builds: the keyed-write rollback build's last entry is a previous-build entry of an older
release, which the previous build's cleanup deletes, and the base release's entries, which nothing
saves or reads now, leave the cache as GitHub evicts an entry no run has read for 7 days.

## The elan home

One restore reads the elan home: the test-arm64 legs of ci.yaml, where the Lean model's targets
run. The airlock's `lean-toolchain` names the only Lean toolchain, so that restore and
ci-caches.yaml's elan job hash that file. If a second model needs another Lean toolchain, add its
key to the restore and to the elan job.
The key includes the runner's architecture because elan and the toolchain are its binaries.
The elan job runs no setup-go and fills no Go family. install-elan puts elan under $RUNNER_TEMP/elan and
`lake build` downloads the named toolchain into it on a miss, which is the whole of what is saved.
The elan job runs on ubuntu-24.04-arm, the runner the reader uses.

The key changes only when the airlock's `lean-toolchain` changes, and a run that finds the key saves
nothing, so the family holds one entry for each architecture. Nothing deletes the entry of a
toolchain the pin moved off: GitHub evicts it once no run has read it for 7 days.

## The zsh packages

`.github/actions/install-zsh` installs Ubuntu's two zsh packages on every test-arm64 leg of ci.yaml,
whose runner image has no zsh. It downloaded them from ports.ubuntu.com on every leg. Between
00:10Z and 00:12Z on 2026-12-17 eight legs of runs 49935975828, 49936824290, 49936828904 and
49937316107 failed in that step before any test ran: curl could not resolve or reach
ports.ubuntu.com, and the step's 22-second limit on a download ended it. Each such failure costs a
rerun of the leg.

So the leg reads the packages from an Actions cache entry first. ci-caches.yaml's zsh-debs job
downloads them on main when the entry is missing, and the key is the SHA-256 of
`packages.txt` (`install.sh --pins`), so a new pin gets a new entry. The action holds a restored
file to its pin as it holds a downloaded one, and refuses one with other bytes. Only an exact hit
is read: a restore that fails part way reports a miss, and the action removes what it left.

Where the entry is missing, as on a pull request that changes a pin, the leg downloads the
packages. Each source has `ci_tools_curl`'s retry ladder (`.github/scripts/ci-tools.sh`), with
20 seconds an attempt. Where ports.ubuntu.com does not serve a package, the leg reads it from
Launchpad (`launchpad.net/ubuntu/+archive/primary/+files/<file>`), which serves the same files,
and asks Launchpad first for the packages after it, so an outage of either host costs one ladder.
Bytes other than the pin are no outage, so no other source is read after them.

Launchpad is Canonical's, as ports is, so one outage can reach both: the cache entry, not the second
source, is what keeps such an outage from failing a leg. Neither source is a row of
`.github/ci-tools.yaml`, so tool-fallback.yaml reads Launchpad in a job of its own, daily
(.github/ci-notes/ci-job-tool-fallback.md#the-zsh-packages-second-source).

Nothing deletes an old entry: an entry is about 5 MB, and GitHub evicts one no run has read for
7 days.

zsh stays on every leg, not only on the legs whose tests read it: it is on PATH, and
`tools/bazelci/runtimeinputs/runner_tools.txt` names it, so its bytes are in every test's
`LEGION_RUNNER_TOOLS` key. A leg without it would give its tests other keys than every other leg's.

## A Bazel job's host go is Bazel's Go SDK

A job that runs `.github/actions/setup-bazel` and runs a host `go` gives setup-bazel `host-go: 'true'` and runs no actions/setup-go.
Its host go runs in the graph checks' `go list`, each leg's `go tool test2json`, setup-bazel's `export-go-env`, the steps that build with `go` or run `go run`, and the tests outside the sandbox, which find it on the PATH and GOROOT that `.bazelrc` passes them.

The host go is the Go SDK Bazel already uses.
rules_go's go_sdk extension takes its version from go.work (`MODULE.bazel#go_sdk.from_file`) and fetches that go.dev archive, whose sha256 MODULE.bazel.lock's facts hold, into Bazel's output base, from the repository cache setup-bazel restores first.
The extension also writes the repository go_host_compatible_sdk_label, whose defs.bzl names the first SDK that runs on the host.
`.github/actions/setup-bazel/host-go.sh` finds that repository and the SDK's with `bazel mod dump_repo_mapping`, fetches both with `bazel fetch --repo` and reads the output base with `bazel info`.
None of the three loads or analyses a target, so the step adds no analysis for a later Bazel command to discard.
They pass no startup option, and every later Bazel command of the job reads the same rc startup line (`.bazelrc`'s `startup --host_jvm_args`), so the server they start serves the rest of the job and none replaces it.
The usual way to reach that SDK, `bazel run @rules_go//go -- env GOROOT`, builds go_bin_runner, so it analyses targets that the job's next Bazel command, with other options, discards.

The step runs after the repository cache's restore, so the SDK comes from that cache, and before the sandbox step, which reads the `GOCACHE` and `GOMODCACHE` that `export-go-env` exports from the host go, and the identity step, which hashes the `go` and `gofmt` on PATH.
It exports `GOROOT` as the SDK repository's path, `external/<repository>` under the output base, and not the path that resolves to: go takes its root from its executable's resolved path, and a repository contents cache moves the SDK into a directory with a new name for each entry.
`GOROOT` and `PATH` are in each test's key (`.bazelrc`'s `test:ci --test_env=GOROOT` and `test --test_env=PATH`), so when a job first takes its host go from Bazel each cacheable test of its legs runs once more, and the keys then stay put.
A missing SDK, a failed command or a version that differs from go.work's fails the step with its cause; no job falls back to the runner image's Go, which is another version.

Why: Go 1.27.3 is in no hosted runner's tool cache, so setup-go downloaded and unpacked the whole toolchain in each such job, on the critical path of each test leg: in merge-group run 50323644911 at `main` `faa4b347`, 35 jobs ran setup-go for 257 s in all, 4 to 10 s each, and each of them then ran setup-bazel, whose Bazel fetches the same archive.

What it changes for the Go families: nothing in their keys.
In a job where a key reads `steps.setup-go.outputs.go-version`, the step with the id setup-go runs `.github/actions/setup-bazel/go-version.sh --output`, which reads the version from go.work as go_sdk.from_file does, its toolchain line first, and gives it in setup-go's form, `1.27.3`.
It downloads nothing and starts no Bazel, so it keeps setup-go's place before the Go cache restores, and each key reads the text of the key its fill saved.
It refuses a version with no patch number.
Go keys a compile on the compiler's own build ID and hides GOROOT for a package of the standard library (cmd/go/internal/work/exec.go, buildActionID), and the two Go installs are one archive, so a restored object is a hit; a link's key holds GOROOT (linkActionID), so a binary the fill linked under setup-go's GOROOT is linked again, from the restored objects.

A job that runs no setup-bazel keeps setup-go, because it would otherwise start Bazel only to get Go.

## The entry the targets job restores

`targets` restores the shared Bazel repository cache and starts the remote cache, as the test legs do: its selection runs `ci-executed` and the graph checks through `bazel run`, and without the cache it built them and the Go builder from nothing on every run, 43 s of a 145 s job in run 49183301731, while every leg waited on it.
`.github/scripts/ci-targets/impacted.sh` runs bazel-diff between base and head on the pull_request route and stores no diff result between runs; the other routes select every test.

## The Bazel caches

Every job of ci.yaml that runs Bazel sets it up through `.github/actions/setup-bazel`, which configures a repository cache (`--repository_cache`) at `/tmp/legion-bazel/repository-cache` and restores it from the Actions cache.
[Why the caches are at /tmp/legion-bazel](#why-the-caches-are-at-tmplegion-bazel), at the end of this section, says why that path and not one under `runner.temp`.
`.github/workflows/ci-caches.yaml` fills it on every push to main (and on a workflow_dispatch with `only: all` or `only: bazel`) in three jobs: `bazel-platforms`, `bazel-repository` and `bazel-superseded`.

No job sets, restores or saves a Bazel disk cache.
The remote cache in R2 ([The remote cache](#the-remote-cache)) holds the builds and test results a job reuses, for main, merge groups, trains and pull requests alike, so no job of ci.yaml saves a Bazel entry in the Actions cache.
Rule 14's `check_no_bazel_disk_cache`, which `check_cache_round_trip` calls, refuses an `actions/cache` step of any workflow or local action that names a Bazel disk cache: a key of the bazel-disk family, or the path `/tmp/legion-bazel/disk-cache`.
It reads the key and the path as written, and with each `${{ inputs.<name> }}` replaced by the input's default or by the value a call gives it.

The repository cache is shared per OS and architecture, one entry per platform (`bazel-repository-<os>-<arch>-<sha>`, restored with prefix `bazel-repository-<os>-<arch>-`).
Every job on a platform resolves its external repositories from the same `MODULE.bazel` and `MODULE.bazel.lock` (the Go SDK, Go modules, Bun binary and workspace packages, `rules_go` and `gazelle`), so one repository cache per OS and architecture serves them all.
A job whose build needs an external repository the shared entry lacks downloads it.
The repository cache is restore-only outside the fill: merge groups, pull requests, schedules and dispatches restore it and save nothing.

`bazel-platforms` runs `bazel/cache-fill.sh platforms`, which follows ci.yaml's jobs and locally called workflows for one `(os, arch, runner)` leg per distinct OS and architecture of a job whose setup-bazel step restores the cache.
`bazel-repository` runs one leg per platform via `bazel/cache-fill.sh repository <os> <arch>`, which runs `bazel build --config=ci --keep_going --nobuild --skip_incompatible_explicit_targets //...`, then, on the platform the `targets` job runs on, `bazel mod graph --output=json` (the module graph bazel-diff reads in `targets`, whose module archives, rules_jvm_external's among them, no `--nobuild` analysis fetches), and then `--nobuild` over that platform's class population (the tests of each class whose test job runs there, without those tagged ci-inner or ci-service-inner), then prunes `$REPOSITORY_CACHE` to entries touched or written during that fill.
The analysis skips explicitly requested targets incompatible with the platform, but still fails on other analysis errors.
`--nobuild` executes zero build actions, resolves every toolchain and `select()` branch for the host platform, and updates repository cache mtimes so the working-set prune keeps what these commands read.
`bazel-superseded` needs `bazel-platforms` and `bazel-repository`, and runs `.github/scripts/cache-superseded.sh commit` once for each platform's base (`bazel-repository-<os>-<arch>`), keeping that base followed by `-<sha>`.
The `-` after a base separates architectures, so one platform's run deletes none of the other's entries.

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

`//.github/actions/setup-bazel:downloader_config_test` checks this routing and integrity with the
pinned Bazel in a fixture checkout and worktree. The test's pinned registry metadata and archives
are declared inputs; its fixture proxy uses loopback, and the test fetches nothing from the internet.

### Test-result inputs and execution evidence

The ci configuration reuses a test result whose action inputs match.
The Go, shell and Bun test macros add `external` to `requires-network` and, by default, `no-sandbox` or `local` targets.
The Go and shell macros and `with_tools_test` can opt out for `no-sandbox` or `local`; the Bun macros cannot.
This also covers the network-only image-package check, both moves-tool suites and the sessions Bun suite, whose remote dependencies are not represented by the sandbox.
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
`LEGION_RUNNER_TOOLS` or a declared tool (Claude Code and Codex among them, `bazel/tools/defs.bzl`),
and the pinned Oh My Pi and uv are installed at a path that names the pinned bytes, which only the
targets that run them inherit (`LEGION_TEST_OMP`, `LEGION_TEST_UV`). Since neither is on PATH, the
runner's identity is the same in a leg that installs one and a leg that does not, so a test leg
installs each only where a test of its part, or a rule that test's data reaches (a timed service
test inherits its service's environment), declares the variable (`.github/scripts/ci-leg.sh`
restores, from the selection's `env_inherit`; Oh My Pi in the prepare step of a test-x86_64 leg,
from Bazel's declared repository of it), and so the docker provider plugin
(`ENVOY_INFRA_DOCKER_PLUGIN`). A tool on PATH still installs in every leg that runs a test: a leg
without it would hash it as missing and re-key every test of the leg.
Postgres read-back remains a separate check of the requested settings.
The values are explicit `test:ci --test_env` entries in the frozen runtime rc file, which the
ordinary invocation verifies and reads; a target must not override them with `env_inherit`.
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
A sandboxed test whose target starts its servers itself is eligible for reuse on the terms of every other test: its target names them in `services` (`bazel/go/services.bzl`), its action starts them from the pinned binaries in its runfiles and stops them, and it runs under linux-sandbox with `block-network` ([The sandbox](#the-sandbox)), so it reaches no server and no address outside its declared inputs.
Such a sandboxed target reads no job's server. One tagged `requires-network` keeps `external`, as does one tagged `local` unless it opts into caching with every input declared. A service owner tagged `no-sandbox` stays `external` even with that opt-out.
Neither a test's duration nor a comparison of its own results is a condition of its eligibility.
The daily run with no cache runs every test that may be served from the cache again from nothing and names each whose result differs ([The daily run with no cache](#the-daily-run-with-no-cache)).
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
  `mise` is left out although that observation saw it run: `//scripts:stage1_skeleton_test` runs it only when the first `tmux` on `PATH` is a script (`scripts/e2e/stage1-skeleton.sh:175-183`), which the observation's own `tmux` shim was, and CI's first `tmux` is a binary.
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
  The service step of `.github/scripts/ci-leg.sh` calls `services` over the job's own container, as `--images-json` and `--settings-json` (`BROWSER_IMAGE` and `BROWSER_CONTAINER_OPTIONS`, which test-browser sets and a test-browser leg fails by name without).
  Its ordinary test command reads the resulting frozen runtime rc file with `bazel --bazelrc="$RUNNER_TEMP/runtime.bazelrc" test --config=ci …`.
  The lines are `test:ci`, not `test`: `--config=ci` on the command line expands the `test:ci --test_env=NAME` line in `.bazelrc`, which takes the client's value, after every plain `test` line of every rc file, and before the `test:ci` lines of a `--bazelrc` file; so the file applies only to a command that passes `--config=ci`.

- `--images-json` and `--settings-json` take named JSON objects for services outside `job.services`, such as a container job's own container.
  Those declarations name immutable image bytes and effective settings, never connection coordinates.
  Names must not duplicate a job service.

- The service step of a Playwright test-browser leg, `.github/workflows/dispatch-browser.yaml` and the off-box browser Job share `.github/scripts/dispatch-browser-runtime-inputs.sh`.
  It builds and runs `runtime-inputs browser` from the checkout root and validates both identities before writing them to `runtime.bazelrc` or returning them to the workflow for `GITHUB_ENV`.
  The command reads the container's image and options, the contracts, the generated API files, the leg's tools and the container's PostgreSQL server.
  The web app and the Go programs are Bazel outputs the targets declare, so the command reads neither.

- `.bazelrc` passes all three keys under `--config=ci`.
  A target must not override a frozen key with `env_inherit`: Bazel takes an `env_inherit` variable from the client environment over a `--bazelrc` file's value.

Service JSON must be well-formed Unicode: invalid UTF-8 and unpaired UTF-16 surrogate escapes are refused before decoding can replace them.

These keys invalidate inputs but confer no cache eligibility.
The `cacheable` argument of the Go macros, shell `harness_test` and `step_test`, and `with_tools_test` opts a target out of the `external` that `no-sandbox` or `local` adds; the full-lane browser shards and the machine watch's harness (`//.github/scripts:disk_watch_test`) use it.
It never lifts the `external` of a target tagged `requires-network`.
A test of a job's server keeps `external` until its target starts that server itself.
The macros add the job's server URLs (`bazel/go/services.bzl#JOB_URLS`) to the `env_inherit` of an `external` target without its own services. A Go target tagged `no-test-services` takes none. `go_test`, `go_test_part`, `harness_test`, `step_test`, `bun_test` and `bun_script_test` do so; neither `.bazelrc` nor a leg's Bazel flags pass them to a test.

The BEP artifact retains reused logs but records their provenance in `test-results.jsonl`.
Only results with neither `cachedLocally` nor `executionInfo.cachedRemotely` become this run's Go execution events.
A Go result is a `go_test`'s, or that of a public shell, `service_test` or `timed_service_test` wrapper whose data holds a ci-inner `go_test`; the leg's `go-tests` file lists those labels (`.github/scripts/ci-leg.sh`, `go_tests`), and a shell `service_test`, which holds none, is not among them.
`docs/testing/which-tests-a-ci-job-ran.md` explains the distinction.
A reused result keeps its undeclared outputs: on a local hit and on a disk-cache hit in a new output base, Bazel 8.9.0 lists `test.outputs/<file>` among the result's `testActionOutput` and writes it under the target's testlogs directory, so the pack targets' tarballs are under `test.outputs` whether the result ran or was reused.

### The daily run with no cache

The cache serves a stored result whenever a target's declared inputs match, so a test, or an action it builds, that reads an input it does not declare can be served a stale pass.
The daily run with no cache finds such a test: each day it runs every test that the cache may serve from nothing on `main`, compares each result with the result the same run got with the cache, and names each target whose two results differ.

Which runs owe it.
The scheduled run of `main` (ci.yaml's `schedule`), and a dispatch whose input `daily-comparison` is true, which proves the run on a branch before it reaches `main`.
ci.yaml's workflow-level `CI_DAILY_PAIR` says so: `.github/scripts/ci-targets/targets.py` gives each leg the pair's time limit by it (the `pair_minutes` of each test job in `.github/ci/test-times.json`), and the verdict of `.github/scripts/ci-leg.sh` requires the pair by it.
Each leg's daily step and the `daily-report` job write the same two cases in their `if:`, since a job's `if:` reads no `env`; `.github/scripts/ci-route.test.sh` (`DailyPair`) holds the three equal, with a broken copy that must disagree.

Which tests.
Each leg's daily set is every label of its part not tagged `external` and not withheld (`targets.py`, the manifest's `daily`).
A test tagged `external` executes on every run, so the cache holds no result of it to compare, and the report lists it as not compared.
A test not tagged `external` that inherits a variable naming what the leg's prepare step builds with the cache (the listener images, `LEGION_ENVOY_STACK_BIN`; `targets.py`'s `PREPARED_VARIABLES`) is withheld by name, with why, in the manifest's `daily_withheld`: the run from nothing would run that cached build too, so a stale output there could not show. The report lists each.
So a test that loses `external`, as one whose target starts its own servers from declared inputs does ([Test-result inputs and execution evidence](#test-result-inputs-and-execution-evidence)), joins the daily run with no other change; no tag selects it.

The run from nothing.
After the ordinary run, which reads and writes the cache, the leg's daily step (`ci-leg.sh daily`) runs its daily set again with the same frozen runtime rc file and:

- `--output_base=$RUNNER_TEMP/bazel-from-nothing`, an output base no other invocation of the job uses, so its action cache is empty and every action of the set executes: a stale build output shows as a difference, not only a stale test result;
- `--remote_cache=`, `--noremote_accept_cached` and `--noremote_upload_local_results`, so it reads nothing from the remote cache and writes nothing to it, and `--nocache_test_results`;
- `--experimental_convenience_symlinks=ignore`, so `bazel-testlogs` and the other links still point at the ordinary run's output base, where the verdict and the comparator run.

`leg-evidence.sh`, keeping the run's evidence, writes `leg/fresh/cache-hits.txt` from the run's build metrics: one line for each runner that took an action from a cache (`remote cache hit`, `disk cache hit`) and for any hit in the output base's action cache, and one line when the BEP is missing or holds no metrics or no action summary to show it.
The leg's verdict fails on any line of it, so a run a cache served is never read as one from nothing.
`bazel-cache daily` then compares each target of the set, its summary and each run, shard and attempt, and writes each target's `comparison.json`: its `result` (`same`, `differs` or `unknown`, the last where a side's evidence is missing, incomplete or reused), both summary statuses, and `cachedOrigin`, whether the cache served the ordinary run's results (`cache`, `executed` or `mixed`). The verdict also requires the run from nothing to pass, so two equal failures never pass.

The report.
The `daily-report` job (`.github/workflows/ci-job-daily-report.yaml`) runs after every test job and reads the selection and each leg's `bazel-bep-<job>-<leg>` artifact with `.github/scripts/daily-report.sh`.
It reads each target from those fields, never from the problems' wording, and counts the tests selected, compared, tagged `external` and withheld, and the compared ones in four kinds: the same with the cache serving the ordinary result (a cached result checked), the same with both sides executed (no cached result to check, listed by name), failed on both sides (a failure is never served from the cache), and differing.
It names each target that differs or failed on both sides, and each it could not compare: a leg whose artifact is missing, whose daily step never ran, whose set is not the selection's, whose run a cache served, or a target with no comparison record or no result in it.
A run that compared no target, or whose compared results none came from the cache, checked no cached result and is UNKNOWN, never a pass.
It fails on any difference, failure on both sides or UNKNOWN, writes `report.json` and `report.md` to the artifact `daily-comparison-report`, kept 90 days, and to the job's summary.
Its token reads the contents alone: it reads only its own run's artifacts.
`ci-ok` needs it, so the scheduled run's `ci-ok` fails on a difference and the repository's owners see it.

A difference means the target reads an input it does not declare, or is flaky; `skill://developing-ci` asks for the fix, declaring the input or fixing the flake, within a day.
The scheduled run is held to no time bar, as no change waits on it.

### The sandbox

Each CI job that builds or tests runs Bazel's sandboxed actions under linux-sandbox: `.github/actions/setup-bazel` allows the unprivileged user namespaces it needs, which Ubuntu 24.04's AppArmor refuses until `kernel.apparmor_restrict_unprivileged_userns=0`, and once it has one it adds the option lines of its `sandbox.bazelrc` to `~/.bazelrc` (`build --spawn_strategy=worker,linux-sandbox,local` and the socket blocks below).
Each Bazel command a later step of the job runs reads `~/.bazelrc`, since none passes `--nohome_rc` or `--ignore_all_rc_files`: a leg's tests and builds, the `build` job's build, `bazel run` steps, `.github/scripts/ci-targets/targets.py`'s queries, and bazel-diff's `info`, `query` and `mod` in `.github/scripts/ci-targets/impacted.sh`'s worktree of the base commit.
The base commit's commands read the lines harmlessly: a Bazel over any tree accepts plain options, and those commands run no sandboxed action (the case `test_base_hashes_with_head_home_rc_and_refuses_an_undefined_config` of `.github/scripts/ci-targets/targets.test.sh` hashes, through `impacted.sh`, a base that defines none of the head's lines under the job's home rc).
They are plain option lines, not a config of the checkout's `.bazelrc`, for two readers: a developer runs `--config=ci` too (`docs/testing/running-tests-with-bazel.md`), on machines with no linux-sandbox, where the pin would stop every command at its start; and a CI job runs Bazel over older trees too (`impacted.sh`'s hashing of its base, an older commit's build), whose `.bazelrc` defines no config of this change, and a `--config` that names an undefined config stops Bazel there.
`.bazelrc` disables network access by default for sandboxed build and test actions. Under linux-sandbox, an untagged action and one tagged `block-network` each get a network namespace whose one interface is its own loopback.
Such an action reaches no address outside the runner, nor a server a job runs on the runner's loopback, such as the job's Postgres on 127.0.0.1:5432, and each port its own servers take is free whatever else runs on the runner. An action that must read the network is tagged `requires-network`.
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
CI's selection, a query of `tests(//...)`, keeps manual tests (`.github/scripts/ci-targets/targets.test.sh` selects an independent manual test on the scheduled full route), so a test leg runs both on every merge group, train and daily run; a pull request leaves them out, as it leaves out every `external` test ([the pull-request selection](ci-job-targets.md#the-pull-request-selection)).

A test tagged `requires-docker` (`bazel/sh/defs.bzl`, `docs/testing/running-tests-with-bazel.md#tests-that-start-containers`) runs in the sandbox with `requires-network`, so it shares the runner's network namespace, where a Docker daemon answers and publishes its containers' ports; it is cached, since the images it starts are `oci_load` targets in its data.
In a test leg whose part holds a requires-docker test (targets.py's `docker` fact, which `ci-leg.sh restores` puts out as `docker`, and `setup-bazel`'s `test-docker` input reads), `setup-bazel` runs `.github/actions/setup-bazel/test-docker.sh start` beside the sandbox lines, and that script makes the rest of its key true on the runner. Targets also gives the fact to one leg of the canary's class wherever the route keeps the canary and no leg of that class has the fact already, so the canary runs, on an empty leg if need be; a pull request leaves the canary out, as it is `external`, and runs it only as the step of a leg whose part holds a requires-docker test. Every other leg and job, the `targets` job among them, starts no second daemon.

- A Docker of its own, with its own containerd, data root and configurations (a `daemon.json` that sets only the cgroupfs driver and the containers' cgroup, below, and a containerd `config.toml` with the CRI plugin off), at `$RUNNER_TEMP/legion-test-docker/docker.sock`. The job's own Docker, its image builds and its `services:` are untouched, and this daemon's image store holds only what the job's requires-docker tests loaded, which they all share; `docker_refusal` refuses a test whose `images` name a loader outside `bazel/images/tags.bzl`, or whose `env` names the tag of a loader its `images` do not.
- No pull: the daemon runs in a cgroup under the job's own, and an `iptables` and an `ip6tables` rule reject every packet that cgroup's subtree sends but on loopback and to the daemon's own networks (`10.210.0.0/15`), so an image no `oci_load` gave it cannot start.
- No route out of a container: the daemon runs with `--iptables=false`, so nothing writes a MASQUERADE rule for its bridge; a FORWARD rule rejects what its networks send to any other network (the job Docker's published ports, which that daemon's own rules forward, among them), and an INPUT rule rejects a connection they open to the runner. Docker's userland proxy still publishes a container's ports on the runner's loopback.
- No route out of a container on the runner's own network (`NetworkMode: host`), which sends from the runner's network namespace: the daemon runs with the cgroupfs driver and `cgroup-parent` `/legion-test-containers`, a top-level cgroup of root's (so containers that set `--cpus` or `--memory` get those controllers, which no child of the job's cgroup has), and three `iptables` and three `ip6tables` rules close that cgroup as they close the tests' child: no interface but loopback and the daemon's networks, and on loopback only TCP to the local port range.
- No reach to the job's own Docker through a bind mount: the daemon runs as root, so a container may bind-mount any path of the runner, but containerd and dockerd run in one mount namespace of their own in which `/run/docker.sock` is `/dev/null` and `/run/containerd` an empty tmpfs, so a container that mounts either gets none of the job's Docker or containerd sockets (the API's, or a shim's, which execs into the job's service containers). The test containerd's own shims keep their sockets in that tmpfs. A bind of any other runner file still works, and its content is in no test's key.
- No route out of the test: `bazel/tools/with-tools.sh` writes its own process into the cgroup's `tests` child before it loads the images and runs the test, so every process the test starts is in the subtree the rules match. `setup-bazel` adds `build --sandbox_writable_path=/sys/fs/cgroup<that cgroup>` to `~/.bazelrc` for that write.
- Loopback narrowed to one port range: on loopback, two rules for the `tests` child leave open only TCP to ports of the local port range (`ip_local_port_range`, from which Docker's port allocator publishes and the kernel binds a port-0 listener). That is any TCP listener on loopback in the range, not only the test's own containers' ports: the containers of the job's other requires-docker tests and those the job's own Docker published on a port it picked, the Bazel server's command port, and the ports svcinit gives the rules_itest services of tests running at the same time. The first rule also opens the test Docker's networks (`10.210.0.0/15`) to the whole cgroup, so a test reaches every container of the job's other requires-docker tests by its address. The job's servers on fixed ports (its Postgres on 5432, NATS on 4222, bazel-remote on 9092 and 9093) and the resolver on 127.0.0.53 are closed. IPv6 gets the same rules.

The script prints `LEGION_TEST_DOCKER_HOST` and `LEGION_TEST_NET_CGROUP`, which `setup-bazel` adds to the job's environment and such a test inherits (`DOCKER_ENV` in `bazel/sh/defs.bzl`), so both are in its key; each is the same on every runner of one image. with-tools.sh makes the first `DOCKER_HOST`, and a requires-docker test in a CI job with neither fails there.
A runner without `dockerd` gets neither, and `start` says so and succeeds; a second `start` adds no rule twice and starts no second daemon. `test-docker.test.sh` runs `start` and `stop` with stand-ins for the privileged commands.
`//packages/envoy/internal/dockercanary:dockercanary_test` fails where the declared image does not start, where an undeclared one does, where the test reaches the internet, a resolver or 127.0.0.1:5432 or :9092, where a bridged container reaches the internet or the runner's address on its bridge, where a container on the runner's own network reaches the internet or those two ports, and where a container that bind-mounts the job Docker's or containerd's socket finds a socket there; each refused reach stands beside one by the same means that must succeed, and a reach the rules refuse is rejected at once, with a two-second bound for a runner that drops it. Its subject is the runner, so the leg runs it as the step right after `setup-bazel` ("Check the test Docker's contract", ci.yaml) before any test relies on that Docker: tagged `external`, no cache serves it, and tagged `ci-step`, no leg's selection holds it (targets.py's `population`).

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
A `BuildFinished` exit other than 0, 1 and 3 leaves the invocation incomplete, also beside a confirmed failure: Bazel ends with 1 (`BUILD_FAILURE`) or 3 (`TESTS_FAILED`) only where every target it asked for ran to a result, and an exit such as 34 (remote), 36 (local environment), 37 (internal) or 39 (remote cache eviction) says one did not. The report names that exit as `infrastructure_exit`, absent for any other run, so `merge-bot-check failed-targets` marks the leg's file infrastructure.
In `test` mode, a test target needs its summary and all native attempt identities, not just a successful build or shard.
In `build` mode, a compile-only test target with one successful own build completion and no announced test execution needs no test events, but still needs complete build and invocation evidence.
Where test execution is present, either mode judges all its native results.
A failed native build of a test target is its terminal `FAIL` when no test result or summary was announced: Bazel posts neither for a test that failed to build.
Each target whose own build failed carries `failure`: its `class`, the category and code of the failure detail of its `TargetCompleted` (`spawn.NON_ZERO_EXIT`, or the category alone where it names no code), and its `log`, the first line that holds text of the stderr of the failed action the event names as its root cause, cut to 500 bytes, empty where that stderr cannot be read.
Bazel writes that stderr under `bazel-out/_tmp/actions`, which the next command of the output base empties, so `--action-logs DIR` reads each from `DIR` by its base name, where `leg-evidence.sh` keeps them; without it, and with `--follow`, each is read where the BEP names it.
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

Each job of this repository's runs that builds or tests through `.github/actions/setup-bazel`, and receives the four secrets below, reads and writes the Bazel remote cache in R2.
It needs four secrets, all set: `LEGION_CACHE_R2_ENDPOINT` (the bucket's S3 API host, `<account id>.r2.cloudflarestorage.com`, no scheme), `LEGION_CACHE_R2_BUCKET`, and the one read/write key, `LEGION_CACHE_R2_ACCESS_KEY_ID` and `LEGION_CACHE_R2_SECRET_ACCESS_KEY`, which a workflow passes as `cache-r2-endpoint`, `cache-r2-bucket`, `cache-r2-access-key-id` and `cache-r2-secret-access-key`.
The Pulumi stack in `deploy/cloudflare/ci-cache` writes those four secrets, and its `README.md` gives the steps to rotate the CI key.
A job with some of the four secrets but not all warns with the names of the empty ones and runs uncached.
No other bucket stands in for R2.
Until pull request #9457 the cache was in S3, which billed each byte a runner downloaded; R2 bills none, and setup-bazel's fallback to S3 is removed.
The `targets` job and the test jobs of ci.yaml pass the four cache secrets by name to their setup-bazel steps, never `inherit`.
A fork's run gets no secret, and a job with an empty cache input starts no cache: either runs its requested targets uncached.
So does each call that passes no secret: docs-pages.yaml's call of docs-site.yaml and dispatch-browser-nightly.yaml's of dispatch-browser.yaml, whose files declare no secret.
No list of refs narrows the cache: the one R2 key serves every run that receives it.
Setup reports `remote-cache=true` only after bazel-remote starts.

The R2 key reaches only setup-bazel's own steps and bazel-remote's environment, never its command line, `$GITHUB_ENV` or a Bazel command: it reaches the cache decision and the step that starts bazel-remote, and a later process of the job that runs as the same user can read bazel-remote's environment.
That step gives bazel-remote an empty session token, so a token the step inherits never goes with the key.
No job of ci.yaml grants `id-token: write`, so neither `ACTIONS_ID_TOKEN_REQUEST_TOKEN` nor `ACTIONS_ID_TOKEN_REQUEST_URL` is set there; `.github/scripts/ci-leg.sh` still removes both from its shell before any Bazel command of a leg, since the build events it writes, which the job uploads, record the client environment.
No other Bazel command of a job of ci.yaml writes build events.
bazel-remote's private process log is not printed or uploaded, since its lines name the bucket.

The cache is the pinned `bazel-remote` row for the runner's architecture, fetched by `.github/scripts/ci-tools.sh`.
It listens on loopback, keeps each blob Bazel writes in its own directory, and queues the blob for the bucket; 16 uploaders send the queue to the bucket over HTTPS in the background.
It signs for the region `auto` and names the bucket in the request path, which minio-go, its S3 client, does for any host that is not Amazon's, Google's or Aliyun's.
Its check of an action result's outputs stays on (its default; no `--disable_grpc_ac_deps_check`): it answers a lookup with a result only when every output blob the result names is in its directory or the bucket, so a result whose outputs did not all upload is a miss.
It keeps each CAS blob zstd-compressed (`--storage_mode=zstd`), in its directory and in the bucket alike, where the key of a CAS blob starts `cas.v2/` and that of an action result `ac/`, a fraction of the bytes each blob costs to store and to download.
Bazel sends and reads uncompressed blobs (no `--remote_cache_compression`): bazel-remote runs on the runner, so compressing between them saves no byte to the bucket.
Bazel gets `--remote_upload_local_results=true`, a 120-second timeout for each remote call (the read of one blob is one call), three retries with at most a one-second delay, and the failure circuit breaker: once at least 10 remote calls were made in 60 seconds and more than 10 percent of them failed, Bazel rejects every later remote call of the command.
Every job that runs setup-bazel also gets `--jobs=64`, and each Bazel command of a job that uses the cache holds at most 100 calls to it at once (`--remote_max_connections=1` and `--remote_max_concurrency_per_connection=100`), as described in [How many actions Bazel runs at once](#how-many-actions-bazel-runs-at-once).

A failing cache does not always leave a job to run its actions on the runner.
A lookup that misses or fails runs the action on the runner (`RemoteSpawnCache.lookup`).
So does a lookup when the cache's capabilities could not be read, with `--remote_local_fallback` and `--incompatible_remote_local_fallback_for_remote_cache`; without both, that fails the action.
A hit is different.
Bazel keeps its default `--remote_download_outputs=toplevel`, since steps execute binaries that a preceding `bazel build` produced, and `--remote_download_regex=.*testlogs/.*` downloads each test's testlogs for the report readers.
Every other output of a hit stays in the cache until an action on the runner needs it as an input.
If that download fails, `AbstractActionInputPrefetcher` reports the input lost and `AbstractSpawnStrategy` throws `LostInputsExecException`.
With `--rewind_lost_inputs`, one of the `build:ci` lines of `.bazelrc`, Bazel runs the actions that make the lost input again inside the same command and goes on; without it, the action that needed the input fails with "Unexpected lost inputs (pass --rewind_lost_inputs to enable recovery)" (failure code `LOST_INPUT_REWINDING_DISABLED`), and every target it reaches fails to build; under `build:ci --keep_going` every other test still runs.
Run 49183301731 failed that way in five of its seven legs, on the GoLink of infra's host, render and pulumilive tests, which read the Pulumi AWS and GCP SDKs' archives (`ec2.a`, 721,691,088 bytes, and `compute.a`, 315,842,090 bytes), and on daemon_group1_test's link.
A command Bazel restarts after a lost input (`--experimental_remote_cache_eviction_retries`, 5 by default) opens `--build_event_json_file` anew on each attempt, truncating it (Bazel 8.9.0's `BuildEventServiceModule`, `Files.newOutputStream`, and the retry loop of `BlazeCommandDispatcher.exec`), so a test that failed before the restart would leave no trace in the BEP the verdict reads.
So a test leg's ordinary run sets that to 0: rewinding recovers the input inside the one command, and the BEP holds every result of the run.
A loss that rewinding cannot recover (`--experimental_max_repeated_lost_inputs`, 20 by default) still fails the action, and the verdict reads each target it reaches as FAILED TO BUILD, of the class `actionRewinding.LOST_INPUT_TOO_MANY_TIMES`, which `merge-bot-check failed-targets` lists as infrastructure, so it names no member of a group.

bazel-remote runs until the runner ends the job's processes after its last step: no step stops it, and an upload still queued then is lost.
So every job that uses the remote cache drains it at its end, whatever Bazel commands it ran and whether they passed: once setup-bazel decides that the job uses the cache, it runs `.github/actions/remote-cache-drain`, a JavaScript action whose `post:` runs `.github/actions/setup-bazel/remote-cache.sh drain`.
GitHub runs a JavaScript action's `post:` at the end of the job that ran the action, after the job's other steps and whatever their result ([`runs.post`](https://docs.github.com/en/actions/reference/workflows-and-actions/metadata-syntax#runspost)), also when a composite action ran it as one of its steps, whose own `post:` the composite action takes on ([the runner's composite actions ADR](https://github.com/actions/runner/blob/main/docs/adrs/1144-composite-actions.md), "Pre/Post Steps in nested Actions"); a composite action has no `post:` of its own.
The drain reads bazel-remote's log for the blobs Bazel wrote (ByteStream writes, CAS puts and action cache puts, less the empty blob, which bazel-remote never sends), and waits until each has an `S3 UPLOAD` line, with `OK` or the error that failed it, or an `S3 DOWNLOAD` that found it, for at most 60 seconds (`BAZEL_REMOTE_DRAIN_SECONDS`), and no longer once bazel-remote has stopped.
A blob whose every `S3 UPLOAD` line names an error, such as a write the bucket refused, is counted failed.
An upload that bazel-remote dropped because its queue was full (`too many uploads queued`) names no blob, so the drain takes the drops off the count it waits for; a blob dropped twice is taken off twice, which can end the wait before another blob's upload finishes, and bazel-remote drops only once 1,000,000 uploads are queued (`max_queued_uploads`, its default).
When a blob is not shown finished, one failed or one was dropped, the drain warns with the three counts, never a line of the log, and the step still succeeds: a lost upload costs a later run a miss.
The runner bounds the post step by the `timeout-minutes` of the step that added it (`Timeout` in actions/runner's `src/Runner.Worker/ActionRunner.cs`), and no setup-bazel step of a job that uses the cache sets one, so only the job's limit bounds it: its wait adds at most 60 seconds to a job whose uploads stay queued, its count of the job's hits below reads each entry it served once, through one `xargs grep`, and its count of the job's downloads lists bazel-remote's directory once, through one `find`.
Then the drain prints one line of the job's uploads, `setup-bazel remote-cache-uploads: accepted=<n> stored=<n> pending=<n> failed=<n> dropped=<n>`: every blob Bazel wrote to bazel-remote, those shown stored in the bucket (an `S3 UPLOAD … OK`, or an `S3 DOWNLOAD … OK` that found it there), and the three counts the warning gives, so a job's line says what of its results reached the bucket whether or not it waited.
Then it prints one line of the job's remote hits, `setup-bazel remote-cache-hits: build=<n> test=<n> unread=<n>`: the action cache entries the job read (`GRPC AC GET … OK`) and did not write itself (`GRPC AC PUT … OK`), each counted once, as test where the entry names an output under `testlogs/`, as build otherwise, and as unread where bazel-remote's directory no longer holds the entry.
And it prints one line of what the job downloaded from the bucket, `setup-bazel remote-cache-s3-downloads: downloads=<n> bytes=<n> unread=<n>`, named for bazel-remote's `S3 DOWNLOAD` lines, which its S3 client writes for R2 as well: each `S3 DOWNLOAD … OK` line is one GET, counted in downloads, of an object bazel-remote then keeps byte for byte in its directory, whose size bytes sums; a download whose object the directory no longer holds is counted unread, and its bytes are not in the sum.
The size is the one the directory holds at the drain, so two cases miscount: an action cache entry that a later write of the job replaced counts at the replacement's size, and since bazel-remote logs `OK` before it reads the body, a download whose copy failed counts at the size a later fetch of that key stored.
The bucket's bill is the measure of what the cache costs; the line is each job's estimate of its share.
Like the warning, the lines hold counts alone.
`remote-cache.sh stop` stops only the recorded PID with the recorded Linux process start time: it is start's cleanup when a start fails, and the tests' entry point; no workflow step runs it.

The remote cache is the one store of the builds and test results a job reuses: setup-bazel sets no Bazel disk cache, so no job saves them in the Actions cache.
A hit the BEP marks `cachedRemotely` came from bazel-remote, which answers from its own directory before the bucket, so it is not by itself evidence that the bucket served the action.
The `test-results.jsonl` execution classes distinguish execution from reuse; they do not measure the bucket's hits.

### How many actions Bazel runs at once

`home-rc.sh` writes `common --jobs=64` to the job's home rc, so every Bazel command of a job that runs setup-bazel reads it, whether or not it uses the remote cache.
`--jobs` bounds the actions Bazel has in flight, a remote lookup among them.
The default is `auto`, which Bazel calculates from host resources.
On the four-core runner in the example below, progress lines repeatedly showed `(4 actions, 0 running)` while remote lookups were pending.
A fresh job has an empty output base and bazel-remote directory, so reusable actions must be looked up in the bucket.
In [job 151938845001](https://github.com/cybermonklabs/legion/actions/runs/49369251668/job/151938845001), the test result was cached, but Bazel reported 1,221 remote cache hits and the step took 154.5 seconds, compared with 133.5 seconds in [a run that executed the test](https://github.com/cybermonklabs/legion/actions/runs/49366755893/job/151930248721).
Bazel's default local CPU budget is `HOST_CPUS`; its local RAM budget is `HOST_RAM*.67`.
These are scheduler estimates, not hard limits on process CPU or memory use.
Input prefetch happens before local resource acquisition, so up to 64 waiting actions can download inputs at once, outside the CPU budget, and each one asks for every input it lacks at once (`AbstractActionInputPrefetcher.prefetchFiles`).
Each blob read has a 120-second deadline, which starts once the read holds a slot of a connection, and each retryable failure counts toward the failure circuit breaker.
Bazel 8.9.0 defaults `--remote_max_connections` to 100 and `--remote_max_concurrency_per_connection` to 100 for gRPC, so it can hold 10,000 remote calls at once.
Those flags limit connections and requests per connection, not the number of actions that Bazel schedules.
`remote-cache.sh start` sets `--remote_max_connections=1` and `--remote_max_concurrency_per_connection=100`, so each Bazel command of a job holds at most 100 calls to the cache at once, and a call past them waits for a slot; uploads, `FindMissingBlobs` and action cache calls share the 100. It sets the second to Bazel 8.9.0's default so that a Bazel upgrade that changes the default does not move the bound.
bazel-remote keeps buffers for each blob read in flight, and on 2026-12-17 it peaked at 7.1 to 10.0 GiB on five arm64 legs that swapped and lost their runner ([the arm64 job's memory notes](ci-job-test-arm64.md#memory-what-bazel-reserves-for-the-largest-actions)).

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
The two Bazel entries come to about 0.46 GB ([The cache footprint on main and the storage limit](#the-cache-footprint-on-main-and-the-storage-limit)), and a job restores one of them.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
The following is the recorded footprint before the graph-only job cut, not the current workflow's total:

- The non-Bazel families measured before the graph-only job cut came to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`).
  The largest were `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (`ci-caches.yaml`, 1.8 to 2.9 GB each).

- Bazel's one family, the repository cache, comes to about 0.46 GB: one entry for each OS and architecture, the two entries a fill of `ci-caches.yaml` saves.
  One repository cache for each job, in place of one for each OS and architecture, would add about 7 GB.
  Builds and test results are in the remote cache in R2, outside this limit.

- So `main` holds about 19.1 GB that runs read.

That leaves no steady 30.9 GB of free room:

- A push to `main` saves its new entries before the old ones go: the Go jobs save about 8.9 GB and the Bazel legs about 0.46 GB, and `refill-superseded` and `bazel-superseded` delete the entries they replace only after every job of their fill has ended.
  When the two refills overlap, the total peaks at about 28.4 GB.

- The families that save a new key on each build, with no job that deletes the old one, grow until GitHub evicts them: `buildkit-blob` (`worker-image.yaml` writes its `cache-to` on main), `codeql-trap`, `index-worker-image` and `go-agent-secrets` (release-envoy-listener.yaml's release_build, about 0.45 GB for each change of the module files, about two a day; [its family](release-envoy-listener.md#go-agent-secrets-release_builds-own-go-cache)).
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
On 2026-12-17 at 13:40:53Z the repository held 44,738,564,578 bytes in 1,136 entries (`gh api repos/cybermonklabs/legion/actions/cache/usage`), 5.3 GB under the limit.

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
A miss builds from the single verified Launchpad archive, including on a pull request, a merge group or a train before main has filled the key.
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

