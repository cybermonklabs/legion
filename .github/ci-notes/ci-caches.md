# Notes for the cache fills

The derivations and the history behind `.github/workflows/ci-caches.yaml`, the workflow that fills
the Actions caches ci.yaml's jobs and the release, results and nightly workflows restore. A
`# why:` line of that file that names this file names the section here that holds the derivation
or the record its text rests on; its other `# why:` lines name sections of
`.github/ci-notes/ci.md`.
A derivation or a history of ci-caches.yaml comes here, and the workflow keeps a line or two beside
the value or the step it is about, with a `# why:` line that names the section. Its longer comment
blocks moved here when it neared the 64,000 bytes .github/scripts/check-workflow-files.sh holds each
workflow file to.

## Why a workflow of its own fills the caches, on a push to main

ci-caches.yaml fills the Actions caches ci.yaml's jobs restore, so a pull request or a merge group
finds them warm. ci.yaml runs on no push to main: the queue tests every change on the tree it
lands as, so a run on a push to main would only test that tree again
(.github/ci-notes/ci.md#why-the-router-runs-on-these-events-and-no-others says it).
No step of that workflow saves a cache entry any more, and the actions it calls save only in a
dispatched or a scheduled run, so the caches it restores need a filler of their own, and
ci-caches.yaml is it.

Why the filler runs on a push: a run reads the cache scope of its own branch and that of the default
branch, and only an event that writes the default branch's scope - a push to main among them -
leaves an entry every later run can read. A save made in a merge group or on a pull request lands in
that run's own scope, which the next pull request's run cannot read, so it would reach nobody.

A leg of a matrix that fails leaves the other running (`fail-fast: false`, in every matrix of the
workflow): a cancelled leg saves nothing, and one architecture's fill has no reason to cost the
other's.

ci-caches.yaml does not fill the cache .github/actions/setup-bun keeps: that action reads and
writes it on main, in the workflows that run there and call it.

## When the workflow runs, and why it has no paths

A push to main is what writes the default branch's cache scope; workflow_dispatch fills a family by
hand, after a Go bump or an eviction. No `paths:`: the three Go families filled on every push hold
the build of many packages of the envoy module (go-notices of every Go release command, the daemon's
and envoy-infra's too) and of the modules they import, so nearly any change to Go code is theirs,
and a push that changes none of it compiles nothing on the restored entry;
the Bazel repository cache is filled on every push too, and the input fills' keys hold the hash of
the files that choose what they hold, not a file list, so what the push touched decides nothing
for them.

A dispatch with `only: bazel` runs the Bazel fills alone: the bazel-units, bazel-repository, go-modules, bun-cache, bazel-superseded and input-fills-superseded jobs ([The Bazel caches](#the-bazel-caches) and [The Bazel input fills](#the-bazel-input-fills)).
The command that fills a branch so: `gh workflow run ci-caches.yaml -R cybermonklabs/legion --ref <branch> -f only=bazel`.
It fills a branch other than main before a measured run of ci.yaml on that branch, such as a run that times the jobs Bazel selects on a scratch branch.
Such a run must restore the go-* entries from main, as a merge group does, so this fill saves none of them on the branch; saved there, they would also add their gigabytes to the repository's cache total, past which GitHub evicts main's entries.
A push counts as `all`.
Each job that runs on `all` alone carries `if: (inputs.only || 'all') == 'all'`, which a push's empty input meets; the Bazel jobs run on either choice.

## One fill at a time per ref, and no cancellation

One fill at a time per ref, and no cancellation: a cancelled run saves nothing, so cutting the running fill short would leave the caches where the fill before it left them, and the next fill would compile both commits' changes.
One at a time also keeps a superseded job's deletes from meeting another fill's save.
The default queue holds the newer run until this one ends, and a push after it replaces the one waiting, since the newer commit's fill holds what the waiting one's would.
A bazel run has a group of its own, so it never replaces a waiting push fill, whose Go families it would not fill.
It fills another branch, where no push fill runs; beside a push fill on main, bazel-superseded deletes only the entries created before the one it keeps.

## Why the superseded jobs alone may delete entries

Reading the tree and the caches is all ci-caches.yaml does but in three jobs: the cache scope needs
no token scope of its own, and nothing in it reports a check or writes an artifact. The
refill-superseded, bazel-superseded and input-fills-superseded jobs alone take `actions: write`, to
delete the entries a fill replaced, and build nothing.

## The Go families, their readers and their runners

Two Go families, each filled by a job of its own on ubuntu-24.04 and on ubuntu-24.04-arm and keyed
on the runner's architecture and on the Go version packages/envoy/go.mod names: go-envoy (the
listener and natsd), which `.github/workflows/dispatch-browser-nightly.yaml#re-record` restores,
and go-envoy-test (the test binary of every package of the envoy module, with go-envoy's objects),
which `.github/workflows/ci-results.yaml#go-checks` restores. No job of ci.yaml restores either:
its jobs build and test through Bazel, whose own caches and the remote cache hold what they compile
(.github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads). Both readers run on ubuntu-24.04,
so no job reads the entries the arm64 legs save.

The third Go family, go-notices (the build of .github/scripts/go-release-notices.sh), is filled by
the notices job, one leg on ubuntu-24.04 and one on ubuntu-24.04-arm, and keyed on the runner's
architecture before its OS and on the Go SDK Bazel fetches for go.work's go line, as
setup-bazel's restore of it is (#what-the-go-notices-fill-builds). Its readers are ci.yaml's
jobs: setup-bazel restores the entry of the runner's architecture on every run into each x86-64
shard entry that runs one of the four `//.github/scripts:go_release_notices_*` targets, whose
configuration declares that restore, and into every other job that puts the Go SDK on PATH, but
`changes`, which reads neither this entry nor go-modules, while main holds no go-modules entry
(#mains-go-notices-entry-where-a-configuration-restores-it-and-in-place-of-a-go-modules-entry).

The key carries `runner.arch` because Go's build cache holds the objects of the architecture that
compiled them: an entry an x86_64 runner filled gives an arm64 job its modules and none of its
objects.

A fill's restore asks for the readers' key, with that key and a `-` as its restore-keys. GitHub
matches the key itself as a prefix too, so an entry of another Go version is restored only when
that version's text starts with this one's (go1.27.30 for go1.27.3), and Go keys every object of
its build cache on the toolchain that compiled it, so such an entry costs only its download. No
entry carries the readers' key itself, so GitHub's matching gives a reader the newest entry whose
key starts with it: the last fill's.

## Why each fill builds on the newest entry of its family

The three Go families are filled again on every push to main: the fill restores the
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
go-envoy-test grew from 690 MB on 2026-11-22 to 2,039 MB by 19:18Z on 2026-11-23, and its restore
in dispatch-browser's binaries job from 15.5 s to 59 s at the median. The module cache keeps every
module version it has downloaded (Go removes none by itself), so it grows only with a change to a
module file, until a Go bump starts the family again: after a bump the fill finds no entry of the
new Go (unless an older version's text starts with the new one's, as the section on the Go families
says) and builds from nothing.

## What the go-notices fill builds

go-notices is filled in a job of its own, `notices`, with one leg on each runner: ubuntu-24.04, the runner of the shard entries that run the four `//.github/scripts:go_release_notices_*` targets, which the family is for, where setup-bazel restores it on every run, and ubuntu-24.04-arm, whose entry the arm64 jobs but `changes` restore in place of a go-modules entry while main holds none ([Main's go-notices entry, where a configuration restores it and in place of a go-modules entry](#mains-go-notices-entry-where-a-configuration-restores-it-and-in-place-of-a-go-modules-entry)).
The job runs the very script those targets run, `.github/scripts/go-release-notices.sh`, with `all`, which runs the builds and notices of all four parts: the same loops over .github/go-release-targets.json, .github/agent-secrets-client-targets.json and .github/envoy-infra-targets.json, with the same GOOS, GOARCH and CGO_ENABLED per target, so the modules it downloads and the objects it leaves are the ones each part compiles from.
One script and not a copy of its loops, because a copy stops warming a target the day the script gains one, and nothing fails: the part just compiles those objects cold on every run.
It runs on a push to main and on a dispatch with `only: all`, and not with `only: bazel` ([When the workflow runs](#when-the-workflow-runs-and-why-it-has-no-paths)), and refill-superseded deletes the entries its save replaced.

The script builds with `-trimpath`, through the GOFLAGS it exports.
Without it, Go writes the absolute directory of each package outside GOROOT into that package's action ID (`cmd/go/internal/work/exec.go` of go1.27.3, `buildActionID`); with it, the action ID names the package's module and version instead.
This job builds in `~/go/pkg/mod` and the runner's checkout, and the targets in setup-bazel's GOMODCACHE and their runfiles, so without it a target finds no compile of this job's it can use.
In run 47819957340 the one target the four were split from restored main's entry, moved it to GOMODCACHE and GOCACHE, and still ran out its 900 s, while main's own notices step, which read that entry at the paths it was built at, took 90 to 113 s.
Go also writes into the action ID whether the build takes `-trimpath` (the same function's `trimpath` line), so an entry saved before the script took it gives a build with it the modules and no compile.

The job runs the script with `XDG_CACHE_HOME` an empty directory under the runner's temporary directory, so `scripts/go-third-party-notices.sh` builds go-licenses on every run, at `$XDG_CACHE_HOME/legion/go-licenses-<version>-<go>-<os>-<arch>`, as each target does: a target's HOME is its test's `$TEST_TMPDIR`, where it finds no go-licenses, so each part builds its own.
That build then reads and writes this job's build cache, and the working set's end keeps what it used.
With the default `~/.cache/legion`, where the restore puts the go-licenses an earlier fill built, the script would find that binary and build nothing, and the end would delete those compiles, so each target would compile go-licenses cold on every run.
The go-licenses build takes the caller's GOFLAGS, `-trimpath` among them, with its own `-mod=readonly` after them, which go reads as the one that holds.
`~/.cache/legion` stays in the path list, restored and saved as the entry holds it: actions/cache hashes the path list into the entry's version, and setup-bazel's restore names the three paths main's entry was saved under, so a list without it would miss that entry before this job's first save.

The key names the runner's architecture before its OS, as setup-bazel's restore does, and the version of the Go SDK Bazel fetches for go.work's go line.
The job puts that SDK on PATH as the go-modules job does (`bazel run @rules_go//go -- env GOROOT`) and reads its version as setup-bazel's Go SDK step does, in a step whose id, `go-sdk`, is that step's too, so the key it saves under is the text setup-bazel's restore asks for, which rule 14 of check-workflow-files.sh holds.
That step also sets GOMODCACHE and GOCACHE to the entry's `~/go/pkg/mod` and `~/.cache/go-build` for the steps after it, in place of setup-bazel's paths under /tmp/legion-bazel, which its own go reads, so it writes no path the restore names.

## What the go-envoy fill builds, and why it runs no vet

go-envoy keys on packages/envoy/go.mod's Go. Each push fills it again from its newest entry
(.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family), one leg
per runner.

The envoy job builds the listener and the in-process NATS server's natsd, the two binaries the
Envoy stacks start. An -o ending in a separator names a directory, so both main packages build in
one command.

The fill runs no go vet, on purpose (PR #5289): with one, full or -stdmethods alike, the saved x64
entry was 475 MB against 202 MB without, so a go-envoy reader that vets reruns cgo for net, os/user
and runtime/cgo, and that is the chosen cost.

The envoy job's time limit. Warm, on its newest entry: 37 s a leg (jobs 138290290861, 138290290676).
Cold, from an empty module and build cache: 61 s and 48 s, the build 37 s and 25 s, before a save of
about 0.5 GB (probe run 45375660275, jobs 138381154486 and 138381153841). 10 minutes is about nine
times the cold.

## Why go-envoy-test is filled in a job of its own

go-envoy-test is filled on go-envoy's Go and runners, in a job of its own, so its restore comes
before every build that writes what it restores: it restores its newest entry, then builds the
listener and natsd as the envoy job does and starts the test binary of every package, and saves. Its
entry holds go-envoy's objects too, built in that job on its own entry. In one job with the envoy
fill, this restore unpacked over that fill's build and needed the
module cache made writable first.

## Why the go-envoy-test fill starts each test binary

The fill builds and starts each test binary of the envoy module with `go test -count=1 -run '^$'
./...`. A `go test -c -o /dev/null ./...` would leave out
one compile per package that a `go test` which runs the binary makes: the compile of the package's
test main. go test compiles the test main of a binary it runs and then deletes without DWARF, and
the test main of a binary `-c` writes with it (cmd/go/internal/test/test.go of go1.27.3 sets the
test main's OmitDebug to `!testC && !testNeedBinary()`), and the compile's action ID hashes that
choice (cmd/go/internal/work/exec.go: `omitdebug %v`), so the two are different entries of
the build cache. `-run '^$'` builds and starts each binary as a `go test` that runs it does, to
the last cached action, and runs no test, since `^$` matches none. Every TestMain of the module
opens a database, a NATS server or a build only when a test asks for one (testdb, testnats and
cmdtest are lazy), but for storetest's: under Main or Run it finds or makes Open's template in
TestMain, and under MainEager or RunEager its filled templates too, only where
DISPATCH_TEST_DATABASE_URL is set (the fill sets none) and never under -test.list; a template it
cannot make fails each test that asks for it, not the binary. So each binary starts and exits;
the fill has no Postgres, so a TestMain that always opened one at its start would fail the fill
and say so. The fill makes no natslive build: the natslive tests are Bazel runs under
`--config=natslive`, whose test binaries Bazel's caches hold, and no reader's host go builds
under that tag (cmdtest's builds in those tests pass none). `-count=1` keeps the fill from saving
test results, as every reader passes it too.

Who reads what. The go-checks job of ci-results.yaml, on ubuntu-24.04, runs `go test` on any
package a `.dispatch/spec` check names (none is named today), and reads that package's test
binary. The jobs of ci.yaml that once restored this family run their suites in Bazel's shard jobs
now, and restore no Go family.

Why the fill stays this broad. A fill of only what the readers above are known to read, a
`go build -buildvcs=false -o /dev/null` of the 1,364 packages with Go files that `go list -deps
-test ./...` names, test variants and test mains left out (290 of the standard library, 1,043
outside it and 31 `main`), then `go test -count=1 -run '^$'` of the five packages
database-skips.test.sh runs, was run in a 2-CPU pod from an empty cache as a trial, and is not
what the fill runs: the build took 303 s and the five test binaries 147 s, and left 1,793 MiB of
build cache, where the fill's own `go list -deps -test ./...` names 1,988 packages (375 test
variants and 246 test mains among them). What the trial leaves out is the compile of every
other package's test variant and test main. Whether any reader reads those was not measured, nor
the download the smaller entry would save on a runner, and a change to what an entry holds waits
for a measurement on a runner. So the fill stays one `go test` of every package.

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
no compile's action ID holds the output's path. Only the arm64 leg builds them, where the envoy-go
jobs that ran those tests with the host go ran; those tests run in Bazel's shard jobs now, and no
job restores the arm64 entry (#the-go-families-their-readers-and-their-runners).

Measured at main 3f98b94d7360, linux/amd64, in a 2-CPU pod, from an empty build cache: the
fill's untagged and three tagged linux builds took 74 s. After them, each of the test's four
builds, run as cmdtest runs it, compiled no package and linked once, where a tag the fill does not
build (`-tags=cipher_no_aws,cipher_no_gcp`) compiled two, the registry and main. In CI before the
fill made those builds, the test took 22.79 s of envoy-go leg 2, and its tagged subtests 1.87 s
(aws), 1.65 s (gcp) and 2.15 s (memory) (merge-group run 46515898707, job 142201218176): the
untagged build in the parent test compiled the closure, and each tagged build after it compiled
the registry and main again.

## Why the fills delete the module zips

Go reads a module it has extracted from its tree, ~/go/pkg/mod/<module>@<version>. The zip that
tree came from, under ~/go/pkg/mod/cache/download/<module>/@v/, is read only to extract the tree
again when it is missing, and by `go mod download` and `go mod verify`: a build checks that the
tree and its .ziphash exist (cmd/go/internal/modfetch/fetch.go, DownloadDir), and the .info, .mod
and .ziphash files beside the zip stay. No job that restores these entries runs `go mod verify`.
One script ran `go mod download` on a module they held: packages/envoy/scripts/forced-order.sh,
in daemon-go's leg 2, which restored go-daemon, and in envoy-go-race's two forced-order steps,
which restored go-envoy-race, two families since dropped. The script took nats-server's tree from
`go mod download -json`, which fetches the zip whenever the cache holds none
(cmd/go/internal/modcmd/download.go calls DownloadZip), so on an entry without zips it would have
fetched that zip on every run. The script now reads the tree's directory from `go list -m -json`,
which fetches nothing, and keeps `go mod download` for a version no cache holds (its -server
2.15.3 and -server 2.10.29 runs). So both Go family fills delete their zips before the save: the end command of
.github/scripts/go-cache-working-set.sh does it. A job that does need a zip downloads it again, as
it downloads a module the entry never held.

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
go-envoy-infra. That set, not `./...` of the module, since go-envoy holds only the listener's and
natsd's modules. On a hardlinked copy of each entry with one of those modules' trees removed, the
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

go-modules and bun-cache are looked up first (`lookup-only`, and no
`restore-keys`: the question is whether that exact key exists, and the answer downloads nothing),
and only a miss runs the build and saves what it left. Each of their keys carries a hash of the
files that choose what the entry holds, and a run that finds its key builds nothing. Each save takes
the key its lookup computed (`steps.<id>.outputs.cache-primary-key`), never a hashFiles() of its
own.

The build can change a hashed file (a go command may add the checksums it fetched to go.sum or
go.work.sum), so a hash taken after the build need not be the lookup's. The save of go-envoy-infra,
a family since dropped, hashed its files again, and its key drifted: in run 45088325195 the lookup asked for
...-85ddfce1... and the save wrote ...-f2bbc22a..., so every push missed the lookup and built for
seven to ten minutes a leg.

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: the browser targets
that launch Firefox or WebKit run in the image this repository builds, which carries both, the
others hold the Chromium Bazel fetches (bazel/playwright), and check-workflow-files.sh rule 14
refuses a save whose restore no job makes.

## What the refill-superseded job deletes, and why it is a job of its own

The entries of go-notices, go-envoy and go-envoy-test that the fills replaced, deleted once each fill has
saved its new one. Each fill saves a new entry, over a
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

A job of its own, so the token that may delete caches is in no job that builds code. Its legs, like
those of bazel-superseded, input-fills-superseded and codeql.yaml's gomod-superseded, run
.github/scripts/cache-superseded.sh, which took the step bodies of ci-caches.yaml's superseded jobs
out of that file when it came near its 64,000 bytes (a file at that size moves its bodies to
.github/scripts).
A cache key is text any build that saves on this ref chose, so the
script never splits or prints one raw: the list stays JSON, jq selects the numeric ids to delete,
and each id is checked to be a number before `gh cache delete` gets it. One leg per family and
architecture, each keeping the key that fill's leg saved, under the output name the fill gives it;
a leg whose fill saved nothing (it failed before its save) skips its steps, and the job runs when
any fill failed, so one failed fill does not stop the others' deletes. Every leg runs on
ubuntu-24.04-arm: gh and jq need nothing of an x64 machine.

## What envoy-infra-superseded deletes

No job of ci-caches.yaml is named envoy-infra-superseded any more: go-envoy-infra, the family
whose superseded entries it deleted, is a family since dropped. Its rule is cache-superseded.sh's
hash mode, which input-fills-superseded runs for go-modules and bun-cache, and codeql.yaml's
gomod-superseded runs for codeql-gomod (.github/ci-notes/codeql.md). A change to the files a key
hashes gives the family a new key, and the entry under the old key is then read by no run of this
ref: left alone it would hold its space until GitHub drops it after seven days unread, and over the
repository's cache limit GitHub evicts the least recently used entries, which can be another
family's live one. An entry the new one supersedes is one of this ref whose key is the new key but
for its 64-hex hash: the same family, and the same runner and Go where the key names them, with
older files, the hashless key included. An entry of another runner or another Go is no such entry
and stays, so a fill that runs once per architecture deletes nothing the other leg saved. None is
deleted unless the new key is among this ref's entries, so a save that did not land leaves the old
entry in place. Each such job is a job of its own, so the token that may delete caches is in no job
that builds code; cache-superseded.sh says how it reads the keys.

## The elan home

No workflow fills an elan cache, so each job that runs a Lean model installs elan on each run: the Lean legs of ci-job-formal-models.yaml (the formal models' deep legs, on a formal-models-deep dispatch), and ci-results.yaml's job formal-models (push and schedule), where a program check names a Lean model.
install-elan puts elan under $RUNNER_TEMP/elan, and `lake build` then downloads the toolchain the model's `lean-toolchain` names into it, on every such run.
None of these runs is on the merge path: the legs at the depth ci, `//tests/models:airlock_ci_test` among them, read no elan home, since their lake is the lean_toolchain ci_tool repository's.
Each install-elan step's limit is 2 minutes: its longest successful cold install recorded, 1 s (2026-11-24, run 45459828930, job 138684677821, the last miss of the fill job this file had), times 1.5 and rounded up to a whole minute is 1, and R3 of dispatch://INFRA-7800/spec (b-r-step-limit) asks at least 2; neither job's limit rose for it.

## The two fuzz corpus families

Two workflow files keep the Go fuzz corpus of the models, each in a family of its own.

The family `formal-models-fuzz-<os>-<arch>-<model>:`, the runner's OS and architecture and the
model ID with a colon ending the ID, so `airlock:` cannot match `airlock-v2:`, is the formal
models' corpus. ci-job-formal-models.yaml's deep legs restore the newest entry of their model's
prefix, under a key that appends the run ID and attempt, so a failed-only rerun saves under the new
attempt's key, and only a leg of a dispatch on `refs/heads/main` saves, using the restore step's
`cache-primary-key`; a deep leg of any other ref restores but leaves no entry. Both restore and save
name the path `$(go env GOCACHE)/fuzz`, read with GOCACHE unset (Go's `$XDG_CACHE_HOME/go-build`,
else `$HOME/.cache/go-build`): on the arm64 runner, `/home/runner/.cache/go-build/fuzz`.

ci.yaml's shard job restores the airlock's prefix before Bazel runs, and saves nothing, on each
entry whose restores name `airlock-fuzz`: the configuration `arm64-formal-models-airlock` holds
`//tests/models:airlock_ci_test` alone and declares that restore, so the plan carries it into the
one arm64 entry that holds the target, and no other entry restores a corpus that none of its targets
reads (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries). The steps
name no configuration, and the key, its prefix and the path are the deep legs'. actions/cache
hashes the `path` input's text into an entry's version, so the step names the same text,
`${XDG_CACHE_HOME:-$HOME/.cache}/go-build/fuzz`, which setup-bazel's GOCACHE
(`/tmp/legion-bazel/gocache`) leaves as it is.
`//tests/models:airlock_ci_test` holds the restored corpus through @airlock_fuzz_corpus
(bazel/go/fuzz_corpus.bzl), which copies each input of
`.../fuzz/github.com/sjawhar/envoy/internal/cipher/proxyrules/FuzzAirlock` in, so the corpus is an
input of the target and a cached result is keyed on the corpus it ran with. A restore that finds no
entry leaves no directory, and the repository then holds an empty corpus, zero inputs, whose count
is in the key as a restored corpus's inputs are: the leg fuzzes from the seeds alone, as the job's
leg did on a restore miss, and says `Go fuzz corpus: … (0 entries, 0 bytes)`. The rule watches the
directory, so the first run that restores a corpus fetches the repository again, gets another key,
and runs the leg again. The rule returns no repository metadata that marks it reproducible, so the
repository contents cache keeps no copy of it, and each job fetches it from its own restore.

ci-results.yaml's job formal-models restores its family `models-fuzz-corpus-<os>-<arch>-` at both
depths, where a model fuzzes, and saves it at the depth deep alone: the schedule's save is main's,
and a branch's deep call saves to that branch's cache scope, which main does not read
(.github/ci-notes/ci.md#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input).

Nothing prunes either family. GitHub evicts an entry no run has read for 7 days, and a restore
reads only the newest entry of a prefix, so a family holds about a week of entries for each ref
that saves.

## The Bazel caches

Every job of ci.yaml that runs Bazel sets it up through `.github/actions/setup-bazel`, which configures a repository cache (`--repository_cache`) at `/tmp/legion-bazel/repository-cache` and a repository contents cache (`--repo_contents_cache`) at `/tmp/legion-bazel/repo-contents-cache` and restores them from the Actions cache without saving.
A fork's pull-request run skips every Actions cache restore because public source does not make build outputs, test logs or dependencies public (dispatch://INFRA-7803/comment/4ff40863-a2d2-4e36-a6c4-6e291ee2b9b6).
[Why the caches are at /tmp/legion-bazel](#why-the-caches-are-at-tmplegion-bazel), at the end of this section, says why that path and not one under `runner.temp`.
`.github/workflows/ci-caches.yaml` fills them on every push to main (and on a workflow_dispatch with `only: all` or `only: bazel`) in three jobs: `bazel-units`, `bazel-repository` and `bazel-superseded`; the Go module cache and Bun's install cache that setup-bazel also restores have fills of their own ([The Bazel input fills](#the-bazel-input-fills)).

The repository cache is shared per OS and architecture, one entry per platform (`bazel-repository-<os>-<arch>-<sha>`, restored with prefix `bazel-repository-<os>-<arch>-`).
Every job on a platform resolves its external repositories from the same `MODULE.bazel` and `MODULE.bazel.lock` (the Go SDK, Go modules, Bun binary and workspace packages, `rules_go` and `gazelle`), so one repository cache per OS and architecture serves them all: two entries (`Linux/ARM64` and `Linux/X64`, ~0.46 GB together), where one for each of the 49 jobs would repeat the same archives (~7.62 GB).
A job whose build needs an external repository the shared entry lacks downloads it.

No job's disk cache is restored or filled any more.
The fill saved one for each job and architecture, `bazel-disk-<os>-<arch>-[<job>]-<sha>`, built with no test by a `bazel` job of 48 legs, and a job restored its own; a job now reads the remote cache instead, and its disk cache, `$RUNNER_TEMP/bazel-new`, starts empty and holds what the job's own actions make, of which each invocation's cache artifact keeps what its run's scope takes, for the upload job to copy to the bucket (`.github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads`).
The `bazel` job left this workflow with the restore, and the `bazel-disk-*` entries a fill saved before then are deleted by hand on each ref once that change has merged.

`bazel-units` runs `bazel/cache-fill.sh platforms` (one `(os, arch, runner)` leg per distinct OS and architecture across the jobs the workflows declare units for and `changes`).
`bazel-repository` runs one leg per platform via `bazel/cache-fill.sh repository <os> <arch>`, which runs `bazel build --config=ci --keep_going --nobuild //...` and `--nobuild` for every distinct `--config=<x>` batch used by jobs on that platform, then prunes `$REPOSITORY_CACHE` and `$REPO_CONTENTS_CACHE` to entries touched or written during that fill; the leg saves both directories as one entry.
`bazel-repository` runs configured `--nobuild` analysis rather than `bazel fetch --all` (which pulls foreign-platform toolchains no Linux runner uses): `--nobuild` executes zero build actions, resolves every toolchain and `select()` branch for the host platform, and updates repository cache mtimes so the working-set prune keeps exactly what the platform needs.

`bazel-superseded` needs `bazel-units` and `bazel-repository`, and pipes the per-platform repository bases to `.github/scripts/cache-superseded.sh commit-batch bazel-repository-`, where the trailing `-` of each base separates architectures.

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
The two repository cache entries come to about 0.46 GB, and a job restores one of them.

## The Bazel input fills

R13 asks that a job read each fetched input from the bucket, from Bazel's repository cache or from a cache that setup-bazel restores from main's fill, and from its upstream source only what none of them holds.
These are the fills setup-bazel restores, each saved by `.github/workflows/ci-caches.yaml` on a push to main or a dispatch with `only: all` or `only: bazel`, under the conditions in the table.
On a branch, `gh workflow run ci-caches.yaml -R cybermonklabs/legion --ref <branch> -f only=bazel` fills them into that branch's scope.

| Fill (job) | Key | Path | Restored by |
| --- | --- | --- | --- |
| repository cache and repository contents cache (`bazel-repository`) | `bazel-repository-<os>-<arch>-<sha>` | `/tmp/legion-bazel/repository-cache`, `/tmp/legion-bazel/repo-contents-cache` | setup-bazel, prefix `bazel-repository-<os>-<arch>-` |
| Go module cache (`go-modules`) | `go-modules-<os>-<hash>`: the workspace files (`go.work` and `go.work.sum`), each module's `go.mod` and `go.sum`, the two release pin files, the forced-order checksums and both Go tool pin files described below | `/tmp/legion-bazel/gomodcache` | setup-bazel, prefix `go-modules-<os>-`, unless `restore-fills: 'false'` or `restore-go-caches: 'false'` |
| Bun's install cache (`bun-cache`) | `bun-cache-<os>-<arch>-<hash>`: `bun.lock`, the two release pin files and `.bun-version` | `/tmp/legion-bazel/bun-cache` | setup-bazel, prefix `bun-cache-<os>-<arch>-`, unless `restore-fills: 'false'` |

go-modules and bun-cache are looked up first (`lookup-only`), fill from nothing on a miss (setup-bazel with `restore-fills: 'false'`), and save under the lookup's key ([Why a lookup's save takes the lookup's key](#why-a-lookups-save-takes-the-lookups-key)); `input-fills-superseded` then deletes the ref's older entries of each family whose fill saved (`cache-superseded.sh hash`).
setup-bazel also restores main's go-notices entry: on every run in the shard entry whose groups' configurations declare the restore `go-notices`, and in the other jobs except `changes`, in the go-modules entry's place, while main holds none ([Main's go-notices entry, where a configuration restores it and in place of a go-modules entry](#mains-go-notices-entry-where-a-configuration-restores-it-and-in-place-of-a-go-modules-entry)).
The sizes of each fill against the repository's Actions cache limit are measured after the first `only=bazel` dispatch on the branch of INFRA-7803, and a fill that does not fit moves to the bucket (the plan's "Fetched inputs" section).

### The repository contents cache

Bazel 8.9.0 keeps a repository contents cache only when `--repo_contents_cache` names a directory: an empty value turns it off, and the flag is empty unless set (`RepositoryOptions` at 8.9.0).
Gazelle 0.54.0's `go_repository` of a module with a version and a sum is reproducible (`repo_metadata(reproducible = True)`), so each Go module of `go_deps` is kept whole there, as are the Go SDK and the rulesets; setup-bazel's `~/.bazelrc` sets the flag.
In a pod, a fetch of two Go targets with a contents cache wrote 37 entries, 19 of them `go_deps` repositories that the output base linked into it; a second fetch in a fresh output base with the same cache and `--repo_env=GOPROXY=off` passed in 22 s against 154 s, and the same fetch with an empty contents cache failed with `module lookup disabled by GOPROXY=off`.
A fetch that reads an entry touches its `<uuid>.recorded_inputs`, so the fill's prune keeps the entries the fill read, as it keeps the repository cache's.

### The Go module cache

Every workflow that runs Bazel sets `GOPROXY=https://proxy.golang.org`, with no `|direct`, and `GOTOOLCHAIN=local`, and `.bazelrc`'s ci configuration passes both, with `GOMODCACHE`, `GOCACHE`, `GOPATH` and `GOROOT`, to each test: a host go reaches one module host and fetches no toolchain.
setup-bazel sets `GOMODCACHE=/tmp/legion-bazel/gomodcache`, `GOCACHE=/tmp/legion-bazel/gocache` and `GOPATH=/tmp/legion-bazel/gopath`, one path on every runner, so a target that reads them has one key in every run, and, in a job that builds or tests, puts the Go SDK Bazel fetched first on PATH as `GOROOT` (`bazel run @rules_go//go -- env GOROOT`).
The release builds (`bazel/dispatch/defs.bzl`) read the same cache through `--action_env=GOMODCACHE`.
The go-modules job fills it from nothing with what each target that runs the host go reads: `.github/scripts/check-go-work-sum.sh`, whose `go mod download all` also takes the `go.mod` of versions no build selects; `go mod download` in the source of each pinned release; `packages/envoy/scripts/forced-order.sh -resolve-only` for each hooked `-server` run, whose checksums `forced-order.sum` holds; and a `go install` of each tool `gcp_test`'s natslive tests install, read off the `*Tool` constants of `packages/envoy/infra/gcp/clusteredhub_live_test.go`.
It also fills the standalone module graph of the boundary check's golangci-lint at `tools/quality/internal/tools/golangci.go#GolangciVersion`: `GOWORK=off go mod download` of that module version, then `go list -deps ./cmd/golangci-lint` in the downloaded module with `-mod=readonly`.
That loads exactly the modules the target's build of `./cmd/golangci-lint` in that module reads, outside the workspace, and compiles no binary in the fill.
The key holds that pin file in both the fill and setup-bazel's restore.
After the restore, `//.github/scripts:dispatch_envoy_boundary` finds the module's tree with `go list -m` and builds the tool there with Bazel's Go SDK and `GOFLAGS=-mod=readonly`, so a run with `GOPROXY=off GOSUMDB=off` resolves from the cache alone; it is not an outage exception.
One entry serves both architectures: a module's files are the same on each.

### Main's go-notices entry, where a configuration restores it and in place of a go-modules entry

setup-bazel restores main's newest go-notices entry of the runner's architecture, which the `.github/workflows/ci-caches.yaml#notices` job saves from each of ubuntu-24.04 and ubuntu-24.04-arm after it runs `.github/scripts/go-release-notices.sh` with `all`, the script the four `//.github/scripts:go_release_notices_*` targets run, one part each, so the entry holds the modules and the build cache that script used ([What the go-notices fill builds](#what-the-go-notices-fill-builds)).
Its `go-notices` input says when an eligible job restores it.
Its `restore-go-caches` input, true by default, gates both this restore and go-modules.
Only ci.yaml's changes job passes false: its planner and cache helpers build through Bazel and read neither host-Go cache.
The input leaves repository and Bun restoration, Go SDK setup, helper construction and remote-cache behavior unchanged.

A configuration of `.github/ci/configurations.json` asks for the entry by declaring `"restores": ["go-notices"]`, as `x86-64-go-release-notices` does for its four `go_release_notices_*` targets; the plan carries the field into each shard entry that holds a group of such a configuration, and ci.yaml's shard job passes `go-notices: always` to each such entry (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).
Each such entry restores it on every run, whatever the go-modules lookup found, with no end condition, as the architect decided for the lint job, where the one target the four were split from ran before (dispatch://INFRA-7803/comment/56c4d4ad-45e0-428c-83cd-9e75bacb1681), and as the target's move and its split keep (dispatch://INFRA-7803/artifact/cold-execution-path-md, cut 1).
Each part compiles its release commands from that build cache.
In run 47819957340 the one target restored main's entry, saved before the script took `-trimpath`, compiled at other paths than the entry's, and ran out its `long` limit of 900 s, where main's own notices step, with that cache at its own paths, takes 90 to 113 s.
The script now builds with `-trimpath`, so the compiles of an entry saved since match each part's, wherever the part reads its modules and its source from.

Every other job takes `fallback`: the shard job passes it to each entry whose `restores` do not name `go-notices`, and the browser, lint and browser-report jobs use the default.
Except for changes, which disables both Go restores, each restores the entry only where the go-modules lookup took nothing, in place of the go-modules entry main does not hold yet.
The browser jobs retain this fallback even though they do not read the restored build cache: their host Go consumers can read the module cache, as can browser-report's `database-skips.sh --report`.
This tree's go-modules job fills main's scope only once this tree has merged, and no pull request or merge group saves an entry, so until then every pull-request and merge-group run's go-modules lookup misses.
In lint, where it ran then, the one target, `go_release_notices`, downloaded every module and cross-built every release command cold, and ran out its 900 s: 900.4 s in run 47789266992, whose lint log reads `Cache not found for input keys: go-modules-Linux-cf61cdd7…, go-modules-Linux-`.
So, as the architect decided (dispatch://INFRA-7803/comment/d9f442e1-4133-4a2d-9d10-485039a629c8), a job that finds no go-modules entry restores main's go-notices entry in its place.

Either way the restore runs under the go-modules restore's conditions (`restore-cache`, `restore-fills` and `restore-go-caches` not 'false', and no fork's pull request), and in a job that put the Go SDK on PATH, whose version the key holds; under `fallback`, also only where the go-modules lookup took nothing, neither its key nor its prefix (`cache-matched-key` empty).
It is read only (`actions/cache/restore`) and pinned as the action's other restores are.

Its paths are the ones the `notices` job saves, in its order: `~/go/pkg/mod`, `~/.cache/go-build` and `~/.cache/legion`.
actions/cache hashes the path list into the entry's version, and a restore takes only an entry of its own version, so a restore straight into `/tmp/legion-bazel/gomodcache` would miss.

Its key matches the `notices` job's, `go-notices-<arch>-<os>-go<version>-<sha>` (`go-notices-ARM64-Linux-go1.27.3-88398e7d…`, 2.57 GiB, on 2026-12-07, which main's `notices` job saved before this tree): the restore-keys prefix is `go-notices-<arch>-<os>-go<version>-`, and the key is that prefix and the run's own commit, which no entry is saved under, so the prefix takes the newest entry.
setup-bazel's `<version>` is `go env GOVERSION` of the Go SDK that Bazel fetched for go.work's go line (MODULE.bazel's go_sdk), without its `go` and cut at its first space, which the Go SDK step gives as its output `go-version`; the `notices` job reads its own the same way.
Main's `notices` job before this tree keyed on actions/setup-go's `go-version` output for `packages/daemon/go.mod`, the third word of `go version` without its `go`, which names the same release while go.work's go line and main's `packages/daemon/go.mod` name the same Go, 1.27.3 in both today.
Nothing holds those two lines equal (go asks only that go.work's be no lower than a module's), so the version is read off the Go that then uses the build cache and not off a file: where the two lines part, the key names no entry of main's earlier job, and the job reads its caches cold rather than another release's build cache.
The `notices` job saves one entry from each architecture's leg, under that runner's `<arch>`, so a job finds the entry of its own architecture.
Main holds no x86-64 entry until the first push to main after this tree fills one: until then each x86-64 shard entry that asks for it on every run finds none and compiles its parts cold, and an x86-64 job's fallback lookup misses, as before.
Run 47931159252 ran all 28 rows together with every cache off.
Those rows give estimated test bodies of 208.0 s (`legion-linux`), 186.8 (`legion-darwin`), 287.9 (`envoy-infra-linux`) and 299.2 (`envoy-infra-darwin`).
The estimate adds repeated go-licenses builds and pre-compile intervals for module downloads where another part ran first (.github/ci/cold-seconds.tsv).
Its 981.9-second sum is not a measurement of the parts running separately.
Each part's complete cold time must be at most 480 seconds, including setup and teardown.
The sum of those complete times must be at most 1,095.4 seconds.
In the baseline job, checkout took 25.6 s, Go SDK setup 46.0 s and Bazel analysis 43.3 s.
Separate cold runs must measure each part's own setup and downloads before either bound is proven (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).

Right after a restore that took an entry, one step renames `~/.cache/go-build` to `GOCACHE` (`/tmp/legion-bazel/gocache`), and `~/go/pkg/mod` to `GOMODCACHE` (`/tmp/legion-bazel/gomodcache`) where the go-modules lookup took nothing: the paths the job's host go and `.bazelrc`'s ci configuration read.
Where the lookup took an entry, as the restore of `always` does once main holds one, `GOMODCACHE` holds the modules already, and the entry's `~/go/pkg/mod` stays where the restore put it: under `-trimpath` the build cache's keys name each module and version, not the directory go reads it from, so they match wherever the modules are.
It renames rather than copies, since go leaves a module's files and directories read-only and a copy's source could then not be deleted.
Each target must be absent or an empty directory: anything in it was written by a step before, and the step does not mix the two, so a rename onto such a target fails, as a missing source does, and either fails the step with an `::error::` line.
The only host go the steps before it run is the Go SDK step's `go env GOROOT` and `go env GOVERSION`, which create neither directory (go 1.27.3, tried in a pod).

`~/.cache/legion` stays where the restore puts it: it holds the go-licenses that `scripts/go-third-party-notices.sh` built at `${XDG_CACHE_HOME:-$HOME/.cache}/legion/go-licenses-<version>-<go>-<os>-<arch>` in main's `notices` job before this tree; that job now builds go-licenses under an `XDG_CACHE_HOME` of its own and carries the directory from entry to entry as its restore gives it, and nothing under this tree reads it there in a job that finds an entry.
The four `go_release_notices_*` targets run in `x86-64-go-release-notices`, which passes no `--test_env=HOME`, so each part's HOME is its test's `$TEST_TMPDIR`, which .bazelrc gives each test through an empty `--test_env=HOME=`, and each part builds its own go-licenses there.
Each other script of this tree that reads `${XDG_CACHE_HOME:-$HOME/.cache}/legion` reads a directory of its own under it, none of which the entry holds: bazel/affected.sh its copy of bazel-diff, the Bun tests Oh My Pi's native modules, and cancel-started-act.sh its reports.
A configuration that passes the runner's HOME to its tests can share a shard entry with `x86-64-go-release-notices`: in this tree's plan, `x86-64-1` holds a group of it beside that of `x86-64-e2e`, `x86-64-2` beside that of `x86-64-timeout-900-home`, and `x86-64-4` beside those of `x86-64-home`, `x86-64-timeout-900-home` and `x86-64-worker-image`, whose tests then find the entry's `~/go/pkg/mod` under that HOME where the go-modules lookup took an entry.
They read neither it nor `~/.cache/legion`: their go reads the modules through `GOMODCACHE`, which .bazelrc's ci configuration passes, and the notices job's x86-64 leg has built go-licenses under an `XDG_CACHE_HOME` of its own since its first run, so its entry holds no `~/.cache/legion`.

The modules' declared source is still the go.sum files, as R13 (dispatch://INFRA-7803/spec#b-rc-fetch) requires: main's entry is one more cache of main's fill to read them from, which R13 allows, and a module it lacks comes from `GOPROXY`, checked against go.sum.

The end of the fallback: once a push to main has filled go-modules, the first push after this tree merges, every job's go-modules lookup takes that entry by its prefix, so the fallback's restore and move do nothing; the restore of `always` goes on.
Pull request U, which shrinks the upload job after the reuse pull request, deletes the fallback and what this section says of it, and keeps the restore of `always`, the move and the `notices` job; if U opens before main holds a go-modules entry, the fallback stays and U tells the architect.

### The Bun install cache

`MODULE.bazel#bun_install` runs `bun install --frozen-lockfile --ignore-scripts --cache-dir=/tmp/legion-bazel/bun-cache` and keeps the cache (Bun 1.4.4 takes `BUN_INSTALL_CACHE_DIR` over `--cache-dir`, so the rule sets both to that path), and the release builds read it through `--action_env=BUN_INSTALL_CACHE_DIR`, which setup-bazel sets to the same path.
The bun-cache job fills it from nothing on each architecture, whose optional packages are its own: `bazel fetch --repo=@bun_deps`, the root `bun.lock`, then each pinned release's `bun.lock` with the same Bun.
This is the plan's departure 1: Bun reads no tarball Bazel's downloader fetched, and the installed `node_modules` is read at run time and is no action input.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
What `main` holds against it:

- The families that are not Bazel's came to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`), before ci-caches.yaml stopped filling every Go family but go-envoy and go-envoy-test.
  The largest were `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), and `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (1.8 to 2.9 GB each); the dropped families' entries leave main as GitHub evicts them, 7 days after a run last read them, and go-notices, which the `notices` job fills again ([What the go-notices fill builds](#what-the-go-notices-fill-builds)), keeps one entry.

- Bazel's families came to about 11.6 GB while the fill saved a disk cache for each job and architecture beside one repository cache for each OS and architecture, the 50 entries a cold fill of `ci-caches.yaml` saved, read from `gh cache list`.
  `actions/cache` compresses with `zstdmt`, level 3 and no long-distance matching, which keeps about 0.26 of a Bazel disk cache's `du` and about 0.84 of a repository cache's; an estimate from each job's `du` at those ratios gave 15 GB.
  One repository cache for each job, in place of one for each OS and architecture, would add about 7 GB.
  With the disk caches gone ([The Bazel caches](#the-bazel-caches)), the two repository cache entries, about 0.46 GB, are what is left of them.

- So `main` held about 31.3 GB that runs read, and without the disk caches it holds about 19.1 GB, the sum of the two figures above (not read again since).

That leaves no steady 30.9 GB of free room:

- A push to `main` saves its new entries before the old ones go: the three Go fills about 4.4 GB (go-envoy-test's 690 and 708 MB and go-envoy's 123 and 130 MB, the sizes above, and go-notices' 2.57 GiB, main's entry on 2026-12-07, saved before the notices script took `-trimpath`; the size of an entry saved since is not measured) and the Bazel legs the repository caches, about 0.46 GB, and `refill-superseded` and `bazel-superseded` delete the entries they replace only after every job of their fill has ended.
  While ci-caches.yaml filled every Go family, its Go jobs saved about 8.9 GB a push, and the total peaked at about 28.5 GB by the same sum when the two refills overlapped, where it peaked at about 51.8 GB while the Bazel legs saved about 11.6 GB; the peak without the dropped families is lower, and not measured since.

- The families that save a new key on each build, with no job that deletes the old one, grow until GitHub evicts them: `buildkit-blob` (`worker-image.yaml` writes its `cache-to` on main), `codeql-trap` and `index-worker-image`.
  `buildkit-blob` grows about 5.5 GB a day, so `main`'s caches reach the limit within about 3.4 days, and stay there.

- At the limit, GitHub evicts the entries read least recently first.
  The entries that runs read every day are read most recently, so they go last, and the per-build blobs that no run reads again go first: a refill past the limit evicts those blobs, not the entries the next runs restore.

Who can raise the limit, and what it costs:

- A repository's limit cannot pass its organization's (`PUT /repos/{owner}/{repo}/actions/cache/storage-limit`, with repository Administration write).
  The organization's limit takes organization Administration write and a payment method (`PUT /organizations/{org}/actions/cache/storage-limit`), and an enterprise setting can cap it.
  No workflow or agent holds organization Administration write on `cybermonklabs`, so an organization owner makes that change.

- Each repository gets 10 GB of cache storage with its plan, and GitHub bills the storage past 10 GB at 0.07 USD per GB-month, metered on each hour's peak, whenever the limit is above 10 GB.
  So the 50 GB limit costs at most 2.80 USD a month.

## Scratch native ShellCheck profile

This manual diagnostic records native ShellCheck behavior; it is not a production timeout fix or a passing timing claim.
The immutable source baseline is `0fadddb2a317f8e2ad510994843fdb56caea107d`.
Do not merge its manual workflow revision to main.

### Manual route and genuine selection

The already registered ci-caches.yaml workflow keeps its existing input, `only`, and accepts this diagnostic only with `bazel` on a branch whose name starts with `scratch/shell-profile-7803-`.
The default choice, `all`, runs nothing.
It has no push, schedule or reusable-workflow event.
The job also rejects main and the repository's default branch.
The Go command separately requires the manual scratch CI environment.
The ten ordinary fill/delete jobs all have the deliberate constant-false condition, and all explicit permission blocks are contents-read only.
Their unreachable definitions remain so the repository's cache-pair and citation checks can read the existing graph.
The diagnostic calls none of them or their composite actions.
It acquires no role, secret, id-token or cache payload prefix and restores, saves and deletes no cache.
Checkout does not persist credentials, and setup-go has its token empty and caching off.

The scratch revision must be committed before dispatch so HEAD differs from the baseline.
The sole checker source edit is a comment; its ordinary full-trigger branch sees that file change.
The recorder refuses a dirty tracked checkout or a baseline-to-HEAD diff that does not include the actual checker.
It saves the real git diff, immutable base/head, checker digest and exact source inputs.
There is no special all-files switch.
The checker still receives only its normal base argument, chooses its own scope and executes its own queue.
The frozen population is Git's tracked quality-class=shell census, with a NUL-delimited list and each path's SHA-256 and size.
Reconciliation requires exactly one completed native call per frozen path.
This census records coverage; it never feeds an alternative execution selector.
The underlying trace records the real full-trigger branch, split, nproc and memory-derived jobs value.

The install command fetches this architecture's ShellCheck archive from the actual ci-tools.yaml row, verifies its SHA-256, extracts the native binary and verifies its version.
It retains the row, URL, archive digest, binary digest and complete version output.
The runner verifies the archive and executable again against the checked-out pin.
No Docker process runs.
An executable symlink named shellcheck temporarily places the Go recorder before the verified native binary on PATH.
Each call keeps the original argv, stdout, stderr and exit status.
The checker retains its native version, `--norc --severity=error --format=gcc --`, one process per file, serial files of at least 409600 bytes, 4 GiB per small-file slot and nproc cap.
No production target, timeout or memory protection changes.

### Rows, usage, concurrency and phases

Each call writes an independent atomic start JSON before launch and an end JSON after wait in rows/.
The row holds argv, path where applicable, child PID, Unix-nanosecond start/end, monotonic elapsed nanoseconds, user/system CPU nanoseconds, Linux child peak RSS in KiB, exit status, signal and raw exec.Start/Wait error text, including ordinary nonzero exits.
An end row's omitted zero CPU field means wait reported zero at its accounting resolution; a start alone has no measured usage.
The version call is retained but excluded from the population.
Separate checker start/end rows bracket only the actual checker command, not tool installation, manifest preparation, reconciliation, upload-path validation or upload.
Its status remains in the raw row even when recording fails.
Raw checker stdout and timestamped bash trace/stderr remain separate files.

summary.json lists every effective input and its calls, and marks missing, censored, duplicate and invalid records.
Missing or censored input has no invented elapsed time or RSS.
Completed intervals use half-open boundaries; an end exactly at another start does not overlap.
The summary derives observed peak overlap, small/large overlap and the union of completed busy intervals from timestamps, not configured slots.
It also retains large/small phase envelopes, complete-call CPU totals and the largest individual child peak RSS.
Those peaks are not summed or presented as concurrent RSS.
Completed-only overlap is incomplete when calls are censored; it is not a claim that the configured cap was achieved.
Launch/wait brackets include wrapper and recording overhead and bound, rather than exactly locate, native process lifetimes.
Wall-clock jumps can affect overlap; monotonic elapsed time is retained independently.
The diagnostic adds an executable wrapper, JSON writes, bash tracing and one memory sample per second.
Its overhead is not subtracted or assumed negligible.

The runner retains lscpu, nproc, uname, proc CPU and memory information and cgroup memory limits/peak where available.
memory-samples.jsonl records timestamps, host meminfo and cgroup current/peak bytes every second during checker observation.
Unavailable cgroup files are explicitly recorded, never zero.
These samples include other runner/cgroup work and may miss short peaks; cgroup peak can include setup before observation.
Child wait RSS remains the per-file measurement.
The trace plus the checker and per-file brackets expose selection/setup, the serial large-file phase, the small-file queue and completion.
The preparation phase has its own start/end/status JSON.
GitHub's step metadata supplies checkout, SDK setup, reconciliation, upload-path validation and upload duration separately; the first-step and pre-upload timestamps are additional boundaries, not a substitute for those metadata.
Retain that real job metadata with the artifact.

At 300 seconds the diagnostic records that the production bound has passed and continues observing.
Its separate 20-minute observation ceiling per population sends TERM, then KILL to the entire process group after five seconds and retains missing/censored rows.
A censored observation exits 124 even when reconciliation reports incomplete coverage; the actual checker exit remains in checker.end.json and the incomplete summary is retained.
The job's 50-minute ceiling leaves preparation and artifact time outside those two observations.
These ceilings do not change the production target's 300-second bound.
An over-300-second complete observation remains an over-bound result.

The second population is a separate negative control.
It appends the existing error fixture after the tracked checker's unconditional exit, without changing its running queue.
It preserves the original manifest, records an exact planted patch and effective hashes/sizes, and runs the same genuine full-trigger checker over the same tracked paths.
The control requires complete coverage, a native exit of 1 on that path, its SC1087 gcc diagnostic and a nonzero checker exit.
The workflow asserts that expected failure while retaining both original command statuses.
It restores the input on ordinary return; cancellation discards the ephemeral runner checkout.
The planted observation is never compared as an unmodified-population performance result.

### Artifact boundary and remaining real-runner proof

One exact upload root holds only diagnostic evidence: job/preparation boundaries, native pin/install evidence, and separate full/ and planted/ records.
Each population contains manifest.json, population.nul, effective-files.json, trigger.txt, source.patch, source input copies, runner facts, rows/, checker output and phase rows, observation.json, memory samples and summary.json.
The planted population also contains planted.patch; an over-bound run adds production-bound-exceeded.json.
The shell child receives an explicit credential-free environment with a private HOME and TMPDIR.
The executable, native archive and Go caches stay in a distinct private runtime root, never under the upload root.
The identity-out step is immediately before the only upload.
It validates the UPLOADS syntax, rejects globs and exclusions, and supplies that exact path list as the upload's path.
This diagnostic holds no identity values, so the helper relays the paths without reading file contents.
Its success is neither a content scan nor proof that files exist.
The upload requires that helper's success, uses if-no-files-found: error for existence checking and retains records for three days.
No broad runner-temp, home, environment dump, Git metadata, runtime binary or cache directory is uploaded.
Choose an optimization only after a real-runner observation establishes complete coverage, pin/CPU/memory evidence, observed overlap, phases, statuses and the planted failure.
After a cause-level fix, the production proof still requires the complete uncached job on the optimized source, a genuine full trigger, the unchanged 300-second bound and the corresponding planted-error proof.
No timing or attribution is claimed before those runs exist.
