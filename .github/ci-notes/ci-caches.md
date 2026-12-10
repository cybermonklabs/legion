# Notes for the cache fills

The derivations and the history behind `.github/workflows/ci-caches.yaml`, the workflow that fills the Actions caches ci.yaml's jobs and the release, results and nightly workflows restore.
A `# why:` line of that file that names this file names the section here that holds the derivation or the record its text rests on;
its other `# why:` lines name sections of `.github/ci-notes/ci.md`.
A derivation or a history of ci-caches.yaml comes here, and the workflow keeps a line or two beside the value or the step it is about, with a `# why:` line that names the section.
Its longer comment blocks moved here when it neared the 64,000 bytes .github/scripts/check-workflow-files.sh holds each workflow file to.

## Why a workflow of its own fills the caches, on a push to main

ci-caches.yaml fills the Actions caches ci.yaml's jobs restore, so a pull request or a merge group finds them warm.
ci.yaml runs on no push to main: the queue tests every change on the tree it lands as, so a run on a push to main would only test that tree again (.github/ci-notes/ci.md#why-the-router-runs-on-these-events-and-no-others says it).
No step of that workflow saves a cache entry any more, and the actions it calls save only in a dispatched or a scheduled run, so the caches it restores need a filler of their own, and ci-caches.yaml is it.

Why the filler runs on a push: a run reads the cache scope of its own branch and that of the default branch, and only an event that writes the default branch's scope - a push to main among them - leaves an entry every later run can read.
A save made in a merge group or on a pull request lands in that run's own scope, which the next pull request's run cannot read, so it would reach nobody.

A leg of a matrix that fails leaves the other running (`fail-fast: false`, in every matrix of the
workflow): a cancelled leg saves nothing, and one architecture's fill has no reason to cost the
other's.

ci-caches.yaml does not fill the cache .github/actions/setup-bun keeps: that action reads and
writes it on main, in the workflows that run there and call it.

## When the workflow runs, and why it has no paths

A push to main is what writes the default branch's cache scope; workflow_dispatch fills a family by hand, after a Go bump or an eviction.
No `paths:`: the two Go families filled on every push hold the build of many packages of the envoy module and the modules they import, so nearly any change to that module's Go code is theirs, and a push that changes none of it compiles nothing on the restored entry;
the Bazel repository cache is filled on every push too, and the input fills' keys hold the hash of the files that choose what they hold, not a file list, so what the push touched decides nothing for them.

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

Reading the tree and the caches is all ci-caches.yaml does but in three jobs:
the cache scope needs no token scope of its own, and nothing in it reports a check or writes an artifact.
The refill-superseded, bazel-superseded and input-fills-superseded jobs alone take `actions: write`, to delete the entries a fill replaced, and build nothing.

## The Go families, their readers and their runners

Two Go families, each filled by a job of its own on ubuntu-24.04 and on ubuntu-24.04-arm and keyed on the runner's architecture and on the Go version packages/envoy/go.mod names:
go-envoy (the listener and natsd), which `.github/workflows/dispatch-browser-nightly.yaml#re-record` restores, and go-envoy-test (the test binary of every package of the envoy module, with go-envoy's objects), which `.github/workflows/ci-results.yaml#go-checks` restores.
No job of ci.yaml restores either: its jobs build and test through Bazel, whose own caches and the remote cache hold what they compile (.github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads).
Both readers run on ubuntu-24.04, so no job reads the entries the arm64 legs save.

The go-notices family is retired: no workflow fills it, and no job restores it.
setup-bazel restores the host module cache from go-modules, which ci-caches.yaml's go-modules job fills (#the-go-module-cache).
Native release binaries and the declared host checker use Bazel outputs, not a restored host build cache.

The key carries `runner.arch` because Go's build cache holds the objects of the architecture that
compiled them: an entry an x86_64 runner filled gives an arm64 job its modules and none of its
objects.

A fill's restore asks for the readers' key, with that key and a `-` as its restore-keys.
GitHub matches the key itself as a prefix too, so an entry of another Go version is restored only when that version's text starts with this one's (go1.27.30 for go1.27.3), and Go keys every object of its build cache on the toolchain that compiled it, so such an entry costs only its download.
No entry carries the readers' key itself, so GitHub's matching gives a reader the newest entry whose key starts with it: the last fill's.

## Why each fill builds on the newest entry of its family

The two Go families are filled again on every push to main: the fill restores the
newest entry of its family, runs on it the build its readers run, and saves the result under the
readers' key followed by the commit (`-${{ github.sha }}`), so a reader's prefix match finds the
last fill's entry.

These keys used to name the Go version alone, and the fill saved only when that exact key was missing, so each family was filled once per Go version.
The go-daemon, go-envoy and go-envoy-test entries every job restored on 2026-11-22 had been saved on 2026-11-18 between 13:03 and 13:08Z (go-notices' on 2026-11-19), and at main's e7381b7d4c9 a job that restored them had to compile again 312 of the daemon module's 335 packages and 573 of the envoy module's 618 (`go list -test
-deps -f {{.Stale}}`); from an entry filled five merges earlier, 135 and 321.
The refill-superseded job deletes every other entry of the family once the new one is listed, so each family keeps one entry per runner, as it did before.
A job that is downloading a deleted entry at that moment gets a cache miss:
actions/cache/restore warns and the job goes on, compiling what the entry would have given it, so it is slower, not failed.

## Why each fill keeps only what its own build used

Each fill keeps in the build cache only what its own build used:
a step before the build marks every restored entry unused, the build marks what it reads or writes, and a step after it deletes the rest (.github/scripts/go-cache-working-set.sh).
Without that, an entry grew with each fill:
a build adds the objects of every package that changed and nothing takes the replaced ones out, since Go's own trim deletes only what no build has used for five days and every fill was within that.
go-envoy-test grew from 690 MB on 2026-11-22 to 2,039 MB by 19:18Z on 2026-11-23, and its restore in dispatch-browser's binaries job from 15.5 s to 59 s at the median.
The module cache keeps every module version it has downloaded (Go removes none by itself), so it grows only with a change to a module file, until a Go bump starts the family again:
after a bump the fill finds no entry of the new Go (unless an older version's text starts with the new one's, as the section on the Go families says) and builds from nothing.

## Native Go release builds and notices

The `arm64-release-builds` and `arm64-release-notices` configurations each run whole in a dedicated arm64 shard entry of the same name, outside lint and the four numbered arm64 shards.
Keeping all cross-links in one entry lets them share standard-library compilation for each platform instead of repeating it across runners.
The separate entries also keep release-build and notices cold-job comparisons apart from the numbered shards.
The `release_binaries` macro in bazel/go/release.bzl creates real rules_go binaries in each command's own package, where its private library is visible.
The existing Go wrapper calls that macro, so Gazelle's command declarations remain the source of command sources and dependencies.
The `release_manifests` repository in bazel/go/release_repositories.bzl reads the three existing JSON platform lists without fetching a network resource.
The builds configuration uses Bazel's exact target-tag query over command packages: the generated binaries carry `release-cross-build`, and normal binaries do not.
The query matches complete elements of Bazel's `[elem1, elem2, ...]` tag-list rendering, not tag substrings separated by punctuation.
That query includes future infra commands without a hand-written command list or source classifier.
The repository-cache fill analyzes these non-manual binaries in its `//...` graph batch, with the manual `release_notices` root in its default batch and no separate target-tag batch.
Test-coverage readers exclude tagged binary sets while retaining untagged build sets' compile-only test targets.
The separate `release_notices` root declares one action and one output file per archive.

| Source | Native links | Notice filenames |
| --- | --- | --- |
| .github/go-release-targets.json, legion | cmd/legion in packages/daemon, Linux and Darwin on amd64 and arm64 | `legion-<os>-<arch>` |
| .github/go-release-targets.json, envoy | None | `legion-envoy-<arch>` for cmd/listener; `agent-secrets-<arch>` for cmd/cipher and cmd/cipher-helper together, Linux on amd64 and arm64 |
| .github/agent-secrets-client-targets.json | cmd/cipher in packages/envoy, Darwin on amd64 and arm64 | `agent-secrets-darwin-<arch>` |
| .github/envoy-infra-targets.json | Every Gazelle command under packages/envoy/infra/cmd, Linux and Darwin on amd64 and arm64 | `pulumi-resource-envoy-infra-<os>-<arch>` and `envoy-infra-<os>-<arch>` for the two published archives |

The native build set requests fourteen links: four Legion, two Darwin cipher and two infra commands on each of four platforms, with cgo off and without VCS stamping.
rules_go's builders invoke the SDK compiler and linker directly, rather than the `go build` driver that adds VCS metadata.
There is therefore no native `-buildvcs` flag or `go_binary` stamp attribute to set; the production shell build retains `-buildvcs=false`.
The literal CI `x_defs` remain explicit linker assertions, not workspace-status substitutions.
Legion's five string assignments come from .github/legion-release-stamps.json, which the production release helper and native rules both read.
CI uses a 40-zero revision, release v0.0.0, plugin versions 0.0.0 and the stamped empty contract order v1:.
The infra cross-links add no production version or downloadURL stamps; the independent production schema/stamp assertions remain.
Listener notices leave `CGO_ENABLED` alone; every other notices family sets it to 0.

Each notices action has its own source closure under rules_go's real platform transition, including configured imports and embedded files.
The transition also keeps the current Go-directory aspect and `test_files` controls, so host package loading retains the directory headers it reads.
The listener's native closure retains native cgo selection, while its foreign closure selects the cross platform; its notices action still leaves `CGO_ENABLED` alone.
Each action runs scripts/go-third-party-notices.sh with those sources, workspace/module files, embedded STE/chart licenses and adjacent notices, and the declared SDK and checker.
The aggregate and every notices action hold the shared outage marker directly; the marker is not returned as an extra notice.
The SDK's root LICENSE and adjacent NOTICE files are declared through `release_sdk_notices` because rules_go's SDK provider omits those files.
The SDK is resolved through rules_go's `HOST_COMPATIBLE_SDK` binding, not a guessed generated repository name.
The helper receives that directory in `GO_SDK_LICENSE_DIR` and the execution-configuration checker in `GO_LICENSES_BIN`.
Both license check and report still run, including replaced-module records, and the final file is replaced only after success.
The checker remains `//tools:go_licenses`: tools/go.mod and tools/go.sum alone, `GOWORK=off`, `-mod=readonly`, host OS/architecture and cgo off.
It owns scratch HOME, GOCACHE and TMPDIR, uses an inherited GOMODCACHE without deleting it or its own writable scratch/go-mod otherwise, preserves GOPROXY, and builds with `GOFLAGS="-trimpath -modcacherw"`.
Release and Docker callers keep the helper's normal cached-host and `--install` behavior.
Checker compilation is part of the complete cold native path; no notices-only host cache job runs.
No passing native or complete-job timing is established for these entries.

## What the go-envoy fill builds, and why it runs no vet

go-envoy keys on packages/envoy/go.mod's Go.
Each push fills it again from its newest entry (.github/ci-notes/ci-caches.md#why-each-fill-builds-on-the-newest-entry-of-its-family), one leg per runner.

The envoy job builds the listener and the in-process NATS server's natsd, the two binaries the Envoy stacks start.
An -o ending in a separator names a directory, so both main packages build in one command.

The fill runs no go vet, on purpose (PR #5289): with one, full or -stdmethods alike, the saved x64
entry was 475 MB against 202 MB without, so a go-envoy reader that vets reruns cgo for net, os/user
and runtime/cgo, and that is the chosen cost.

The envoy job's time limit.
Warm, on its newest entry: 37 s a leg (jobs 138290290861, 138290290676).
Cold, from an empty module and build cache:
61 s and 48 s, the build 37 s and 25 s, before a save of about 0.5 GB (probe run 45375660275, jobs 138381154486 and 138381153841).
10 minutes is about nine times the cold.

## Why go-envoy-test is filled in a job of its own

go-envoy-test is filled on go-envoy's Go and runners, in a job of its own, so its restore comes before every build that writes what it restores:
it restores its newest entry, then builds the listener and natsd as the envoy job does and starts the test binary of every package, and saves.
Its entry holds go-envoy's objects too, built in that job on its own entry.
In one job with the envoy fill, this restore unpacked over that fill's build and needed the module cache made writable first.

## Why the go-envoy-test fill starts each test binary

The fill builds and starts each test binary of the envoy module with `go test -count=1 -run '^$'
./...`.
A `go test -c -o /dev/null ./...` would leave out one compile per package that a `go test` which runs the binary makes: the compile of the package's test main.
go test compiles the test main of a binary it runs and then deletes without DWARF, and the test main of a binary `-c` writes with it (cmd/go/internal/test/test.go of go1.27.3 sets the test main's OmitDebug to `!testC && !testNeedBinary()`), and the compile's action ID hashes that choice (cmd/go/internal/work/exec.go:
`omitdebug %v`), so the two are different entries of the build cache.
`-run '^$'` builds and starts each binary as a `go test` that runs it does, to the last cached action, and runs no test, since `^$` matches none.
Every TestMain of the module opens a database, a NATS server or a build only when a test asks for one (testdb, testnats and cmdtest are lazy), but for storetest's:
under Main or Run it finds or makes Open's template in TestMain, and under MainEager or RunEager its filled templates too, only where DISPATCH_TEST_DATABASE_URL is set (the fill sets none) and never under -test.list;
a template it cannot make fails each test that asks for it, not the binary.
So each binary starts and exits; the fill has no Postgres, so a TestMain that always opened one at its start would fail the fill and say so.
The fill makes no natslive build: the natslive tests are Bazel runs under `--config=natslive`, whose test binaries Bazel's caches hold, and no reader's host go builds under that tag (cmdtest's builds in those tests pass none).
`-count=1` keeps the fill from saving test results, as every reader passes it too.

Who reads what.
The go-checks job of ci-results.yaml, on ubuntu-24.04, runs `go test` on any package a `.dispatch/spec` check names (none is named today), and reads that package's test binary.
The jobs of ci.yaml that once restored this family run their suites in Bazel's shard jobs now, and restore no Go family.

Why the fill stays this broad.
A fill of only what the readers above are known to read, a `go build -buildvcs=false -o /dev/null` of the 1,364 packages with Go files that `go list -deps
-test ./...` names, test variants and test mains left out (290 of the standard library, 1,043 outside it and 31 `main`), then `go test -count=1 -run '^$'` of the five packages database-skips.test.sh runs, was run in a 2-CPU pod from an empty cache as a trial, and is not what the fill runs:
the build took 303 s and the five test binaries 147 s, and left 1,793 MiB of build cache, where the fill's own `go list -deps -test ./...` names 1,988 packages (375 test variants and 246 test mains among them).
What the trial leaves out is the compile of every other package's test variant and test main.
Whether any reader reads those was not measured, nor the download the smaller entry would save on a runner, and a change to what an entry holds waits for a measurement on a runner.
So the fill stays one `go test` of every package.

## Why the go-envoy-test fill builds agent-secrets

cmd/cipher's tests build agent-secrets through cmdtest.BuildCommand, which runs `go build
-buildvcs=false -o <binary> <flags> .` in the package's directory with the test's environment (packages/envoy/internal/cmdtest/cmdtest.go, runBuild).
TestTheAgentSecretsBinaryBuildsWithoutThePrompt builds it for windows/amd64, freebsd/amd64 and linux/386.
TestABuildWithoutAStoreLinksNoneOfItsSDK builds it for linux with `CGO_ENABLED=0` and the runner's own GOARCH, untagged and then once with each store's tag, `cipher_no_<id>`.
No test binary holds those objects.
The first three are other targets.
With `CGO_ENABLED=0`, net and os/user build other files, so every package above them has other keys than in the cgo build of the test binaries.
A store's tag leaves that store's file out of the registry, internal/cipher/secretstore/backends, so the registry compiles again, and so does the command, whose action ID hashes its build info, which records the tags (cmd/go/internal/work/exec.go of go1.27.3: `modinfo`).
So the fill makes each of those builds, in the same form.
It reads each store's id off the `//go:build !cipher_no_<id>` line that TestEachRegistryFileIsBehindItsStoresTag holds every registry file but backends.go to start with, so a store added later gets its build with no edit of the workflow.
`-o /dev/null` writes no binary (cmd/go/internal/work/build.go drops a null output) and compiles what a named output does, since no compile's action ID holds the output's path.
Only the arm64 leg builds them, where the envoy-go jobs that ran those tests with the host go ran;
those tests run in Bazel's shard jobs now, and no job restores the arm64 entry (#the-go-families-their-readers-and-their-runners).

Measured at main 3f98b94d7360, linux/amd64, in a 2-CPU pod, from an empty build cache: the fill's untagged and three tagged linux builds took 74 s.
After them, each of the test's four builds, run as cmdtest runs it, compiled no package and linked once, where a tag the fill does not build (`-tags=cipher_no_aws,cipher_no_gcp`) compiled two, the registry and main.
In CI before the fill made those builds, the test took 22.79 s of envoy-go leg 2, and its tagged subtests 1.87 s (aws), 1.65 s (gcp) and 2.15 s (memory) (merge-group run 46515898707, job 142201218176):
the untagged build in the parent test compiled the closure, and each tagged build after it compiled the registry and main again.

## Why the fills delete the module zips

Go reads a module it has extracted from its tree, ~/go/pkg/mod/<module>@<version>.
The zip that tree came from, under ~/go/pkg/mod/cache/download/<module>/@v/, is read only to extract the tree again when it is missing, and by `go mod download` and `go mod verify`:
a build checks that the tree and its .ziphash exist (cmd/go/internal/modfetch/fetch.go, DownloadDir), and the .info, .mod and .ziphash files beside the zip stay.
No job that restores these entries runs `go mod verify`.
One script ran `go mod download` on a module they held:
packages/envoy/scripts/forced-order.sh, in daemon-go's leg 2, which restored go-daemon, and in envoy-go-race's two forced-order steps, which restored go-envoy-race, two families since dropped.
The script took nats-server's tree from `go mod download -json`, which fetches the zip whenever the cache holds none (cmd/go/internal/modcmd/download.go calls DownloadZip), so on an entry without zips it would have fetched that zip on every run.
The script now reads the tree's directory from `go list -m -json`, which fetches nothing, and keeps `go mod download` for a version no cache holds (its -server 2.15.3 and -server 2.10.29 runs).
So both Go family fills delete their zips before the save: the end command of .github/scripts/go-cache-working-set.sh does it.
A job that does need a zip downloads it again, as it downloads a module the entry never held.

go-envoy-test's were measured first, in its scratch runs above:
160 zips and 272 MB of the arm64 entry's module cache (150 and 210 MB on x64), stored as they are, since a zip does not compress again.
The saved entry went from 939 MB to 708 MB on arm64 and from 859 MB to 690 MB on x64, though that fill also kept about 330 more build cache entries, and envoy-go's restore from 20 s to 16 s.
On the entry without zips, `GOPROXY=off go list -deps -test ./...` passed, so every package of the module and of its tests is served from the trees;
with one tree removed from a copy of that cache it failed, naming the module it had to download, and on the entry with zips the same removal passed, since the zip extracted the tree again.

The other four families, measured in scratch run 45743937976:
each fill ran as written here, and for each family one job restored main's newest entry before any fill there saved (before) and one restored the entry the fill saved (after), on the same runner type.
Saved entries, in bytes:

| family | runner | zips deleted | before | after | restore, before / after |
|---|---|---|---|---|---|
| go-daemon | x64 | 202, 275 MB | 1,240,276,083 | 972,221,494 | 34 s / 15 s |
| go-daemon | arm64 | 202, 275 MB | 811,184,022 | 543,878,606 | |
| go-notices | arm64 | 306, 485 MB | 2,444,774,162 | 1,974,345,271 | 63 s / 61 s |
| go-envoy | x64 | 32, 65 MB | 185,401,062 | 122,633,397 | 3 s / 3 s |
| go-envoy | arm64 | 39, 77 MB | 201,671,639 | 129,748,341 | |
| go-envoy-infra | x64 | 202, 310 MB | 1,465,443,294 | 1,167,226,291 | 28 s / 26 s |
| go-envoy-infra | arm64 | 202, 310 MB | 1,892,710,447 | 1,594,620,716 | |

Each restore is one sample.
go-notices' restore is mostly the extraction of its 12 GB build cache, so its zips' 470 MB moved it little.
On each entry without zips the fill's own set listed with GOPROXY=off:
`go list -deps -test ./...` with and without the e2e tag for go-daemon, the former release-notices loop for go-notices, `go list -deps` of the listener and natsd for go-envoy, and `go list -deps -test ./...` plain, with pulumilive,natslive and for darwin/arm64 for go-envoy-infra.
That set, not `./...` of the module, since go-envoy holds only the listener's and natsd's modules.
On a hardlinked copy of each entry with one of those modules' trees removed, the same command failed, naming the module (jobs 139656698136, 139656780003, 139655579434 and 139659218601);
on each entry with zips it passed, since the zip extracted the tree again.

The zips are not left out by a `!` line in the save's path list.
actions/cache resolves its path list with @actions/glob and `implicitDescendants: false` (@actions/cache's internal/cacheUtils.ts, resolvePaths), so `~/go/pkg/mod` yields that one directory, tar archives it whole, and a `!~/go/pkg/mod/cache/download/**/*.zip` line matches no path the glob yields and excludes nothing:
a save and restore of a module cache with that line brought back both of its 2 zips (scratch run 45722872215, job 139585272669).
It still changes the entry's version, which hashes the path list (getCacheVersion), so every restore of the family would have to carry the same line or miss.

## Why a lookup's save takes the lookup's key

go-modules and bun-cache are looked up first (`lookup-only`, and no `restore-keys`:
the question is whether that exact key exists, and the answer downloads nothing), and only a miss runs the build and saves what it left.
Each of their keys carries a hash of the files that choose what the entry holds, and a run that finds its key builds nothing.
Each save takes the key its lookup computed (`steps.<id>.outputs.cache-primary-key`), never a hashFiles() of its own.

The build can change a hashed file (a go command may add the checksums it fetched to go.sum or go.work.sum), so a hash taken after the build need not be the lookup's.
The save of go-envoy-infra, a family since dropped, hashed its files again, and its key drifted:
in run 45088325195 the lookup asked for ...-85ddfce1... and the save wrote ...-f2bbc22a..., so every push missed the lookup and built for seven to ten minutes a leg.

Rule 14 of `.github/scripts/check-workflow-files.sh` resolves a composite call's matrix-dependent inputs only when the action's cache steps read those inputs in a key, restore prefix, path or condition.
A direct restore keeps its matrix expressions as text when its family cannot overlap a shared fill, without inspecting its save.
The check separately requires that some save writes the family.
The check still refuses unresolved matrices needed to match shared fills and saves that name another step's computed key.
It reads a called workflow's inputs as typed values, with each `workflow_call` default, through the shared expression reader (`.github/scripts/workflow_paths.py#workflow_inputs`); an input passed as a runtime expression is unknown, and a key that reads it stays as written, for the refusal to name it.
`bazel/coverage-list.py` reads a local call's inputs the same way.
Its matrices go through the same file's `resolved_matrix`: the product, then the exclusions, then the includes, which add keys without replacing an original axis value; a later include may replace a key an earlier include added, and an include that matches no remaining row becomes a row of its own.
Each include or exclude compares its leaves with GitHub's loose expression equality, as the runner's `MatrixFilter` does: strings without regard to case, mismatched primitive types as numbers, arrays and objects by identity.
A runtime-only part of a matrix stays unknown rather than an empty axis, so an exclusion that depends on it removes no row, and a key that needs an unknown value is refused.
A restore whose condition starts with an input comparison proved false, with no `||`, is skipped even when its later terms read contexts this reader does not model.

## No entry holds the browsers or the browser suite's apt packages

No entry holds the Playwright browsers or the browser suite's apt packages: the browser targets
that launch Firefox or WebKit run in the image this repository builds, which carries both, the
others hold the Chromium Bazel fetches (bazel/playwright), and check-workflow-files.sh rule 14
refuses a save whose restore no job makes.

## What the refill-superseded job deletes, and why it is a job of its own

The entries of go-envoy and go-envoy-test that the fills replaced, deleted once each fill has saved its new one.
Each fill saves a new entry, over a gigabyte for most families, so without this the entries would pile up:
GitHub drops an entry only after seven days unread, and over the repository's cache limit it evicts the least recently used entries, which can be another family's live one.
For each family and architecture this keeps one entry of this ref, the one the fill just saved, and deletes every other one of that family, runner and Go:
those whose key is the readers' key followed by `-`, and the one under the readers' key itself, which the fills saved before they named the commit and which would otherwise win every reader's restore as an exact match.
The family then holds what it held before this change, one entry per runner, in a repository near its cache limit.
A job that is downloading a deleted entry at that moment gets a cache miss:
actions/cache/restore warns and the job goes on, compiling what the entry would have given it, slower but not failed.
An entry of another runner or another Go is no such entry and stays.
None is deleted unless the new key is among this ref's entries, so a save that did not land leaves the old entries in place.

A job of its own, so the token that may delete caches is in no job that builds code.
Its legs, like those of bazel-superseded, input-fills-superseded and codeql.yaml's gomod-superseded, run .github/scripts/cache-superseded.sh, which took the step bodies of ci-caches.yaml's superseded jobs out of that file when it came near its 64,000 bytes (a file at that size moves its bodies to .github/scripts).
A cache key is text any build that saves on this ref chose, so the script never splits or prints one raw:
the list stays JSON, jq selects the numeric ids to delete, and each id is checked to be a number before `gh cache delete` gets it.
One leg per family and architecture, each keeping the key that fill's leg saved, under the output name the fill gives it;
a leg whose fill saved nothing (it failed before its save) skips its steps, and the job runs when any fill failed, so one failed fill does not stop the others' deletes.
Every leg runs on ubuntu-24.04-arm: gh and jq need nothing of an x64 machine.

## What envoy-infra-superseded deletes

No job of ci-caches.yaml is named envoy-infra-superseded any more: go-envoy-infra, the family whose superseded entries it deleted, is a family since dropped.
Its rule is cache-superseded.sh's hash mode, which input-fills-superseded runs for go-modules and bun-cache, and codeql.yaml's gomod-superseded runs for codeql-gomod (.github/ci-notes/codeql.md).
A change to the files a key hashes gives the family a new key, and the entry under the old key is then read by no run of this ref:
left alone it would hold its space until GitHub drops it after seven days unread, and over the repository's cache limit GitHub evicts the least recently used entries, which can be another family's live one.
An entry the new one supersedes is one of this ref whose key is the new key but for its 64-hex hash:
the same family, and the same runner and Go where the key names them, with older files, the hashless key included.
An entry of another runner or another Go is no such entry and stays, so a fill that runs once per architecture deletes nothing the other leg saved.
None is deleted unless the new key is among this ref's entries, so a save that did not land leaves the old entry in place.
Each such job is a job of its own, so the token that may delete caches is in no job that builds code; cache-superseded.sh says how it reads the keys.

## The elan home

No workflow fills an elan cache, so each job that runs a Lean model installs elan on each run: the Lean legs of ci-job-formal-models.yaml (the formal models' deep legs, on a formal-models-deep dispatch), and ci-results.yaml's job formal-models (push and schedule), where a program check names a Lean model.
install-elan puts elan under $RUNNER_TEMP/elan, and `lake build` then downloads the toolchain the model's `lean-toolchain` names into it, on every such run.
None of these runs is on the merge path: the legs at the depth ci, `//tests/models:airlock_ci_test` among them, read no elan home, since their lake is the lean_toolchain ci_tool repository's.
Each install-elan step's limit is 2 minutes: its longest successful cold install recorded, 1 s (2026-11-24, run 45459828930, job 138684677821, the last miss of the fill job this file had), times 1.5 and rounded up to a whole minute is 1, and R3 of dispatch://INFRA-7800/spec (b-r-step-limit) asks at least 2; neither job's limit rose for it.

## The two fuzz corpus families

Two workflow files keep the Go fuzz corpus of the models, each in a family of its own.

The family `formal-models-fuzz-<os>-<arch>-<model>:`, the runner's OS and architecture and the model ID with a colon ending the ID, so `airlock:` cannot match `airlock-v2:`, is the formal models' corpus.
ci-job-formal-models.yaml's deep legs restore the newest entry of their model's prefix, under a key that appends the run ID and attempt, so a failed-only rerun saves under the new attempt's key, and only a leg of a dispatch on `refs/heads/main` saves, using the restore step's `cache-primary-key`;
a deep leg of any other ref restores but leaves no entry.
Both restore and save name the path `$(go env GOCACHE)/fuzz`, read with GOCACHE unset (Go's `$XDG_CACHE_HOME/go-build`, else `$HOME/.cache/go-build`):
on the arm64 runner, `/home/runner/.cache/go-build/fuzz`.

ci.yaml's shard job restores the airlock's prefix before Bazel runs, and saves nothing, on each entry whose restores name `airlock-fuzz`:
the configuration `arm64-formal-models-airlock` holds `//tests/models:airlock_ci_test` alone and declares that restore, so the plan carries it into the one arm64 entry that holds the target, and no other entry restores a corpus that none of its targets reads (.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries).
The steps name no configuration, and the key, its prefix and the path are the deep legs'.
actions/cache hashes the `path` input's text into an entry's version, so the step names the same text, `${XDG_CACHE_HOME:-$HOME/.cache}/go-build/fuzz`, which setup-bazel's GOCACHE (`/tmp/legion-bazel/gocache`) leaves as it is.
`//tests/models:airlock_ci_test` holds the restored corpus through @airlock_fuzz_corpus (bazel/go/fuzz_corpus.bzl), which copies each input of `.../fuzz/github.com/sjawhar/envoy/internal/cipher/proxyrules/FuzzAirlock` in, so the corpus is an input of the target and a cached result is keyed on the corpus it ran with.
A restore that finds no entry leaves no directory, and the repository then holds an empty corpus, zero inputs, whose count is in the key as a restored corpus's inputs are:
the leg fuzzes from the seeds alone, as the job's leg did on a restore miss, and says `Go fuzz corpus: … (0 entries, 0 bytes)`.
The rule watches the directory, so the first run that restores a corpus fetches the repository again, gets another key, and runs the leg again.
The rule returns no repository metadata that marks it reproducible, so the repository contents cache keeps no copy of it, and each job fetches it from its own restore.

ci-results.yaml's job formal-models restores its family `models-fuzz-corpus-<os>-<arch>-` at both
depths, where a model fuzzes, and saves it at the depth deep alone: the schedule's save is main's,
and a branch's deep call saves to that branch's cache scope, which main does not read
(.github/ci-notes/ci.md#why-the-ci-results-workflows-are-a-pair-and-why-their-jobs-hold-no-private-input).

Nothing prunes either family.
GitHub evicts an entry no run has read for 7 days, and a restore reads only the newest entry of a prefix, so a family holds about a week of entries for each ref that saves.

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

### Test-result inputs and execution evidence

The ci configuration reads a test's result back from the remote cache, or from the job's own disk cache, where its action inputs match an earlier run's.
No required test target is tagged `external`: a target that cannot be made cacheable on declared inputs is a finding to fix, not an exception.
A test's key holds its sources, dependencies, declared data, flags and test environment, so each input that decides a result is declared:
the tools a target runs are in its data through `bazel/tools/defs.bzl`, at the pins of `MODULE.bazel` and `.github/ci-tools.yaml`;
the images and settings of the services a job starts are the fixed strings `LEGION_SERVICE_IMAGES` and `LEGION_SERVICE_SETTINGS`, which `.bazelrc` passes to every test and `.github/scripts/check-ci-images.sh` rule 11 holds to the workflows' `services:` and their port-5433 Postgres;
the runner image's programs are the hash `LEGION_RUNNER_TOOLS`, which `.github/actions/setup-bazel` writes;
and a configuration's own `--test_env` values, such as the image digest a browser leg starts, are in its flags.
No hash of a workflow file enters a key, so an edit to `ci.yaml` that changes none of these keeps every result.
A target that fetches at its own run time is in `bazel/fetch/targets.json`, whose marker lets the upstream outage drill force it to run ([The Bazel input fills](#the-bazel-input-fills)), and the daily audit runs every action again with no cache read and compares what it gets with what the cache holds (`.github/ci-notes/ci.md#the-remote-cache-each-bazel-job-reads`).

A reused result's logs are the earlier execution's, not this job's: `bazel-cache ran` reports each result as `ran`, `served`, `disk` or `local`, and `docs/testing/which-tests-a-ci-job-ran.md` says how to tell a test that ran in this job from a reused pass.
A reused result keeps its undeclared outputs: on a local hit and on a disk-cache hit in a new output base, Bazel 8.9.0 lists `test.outputs/<file>` among the result's `testActionOutput` and writes it under the target's testlogs directory, and a served result's testlogs reach the runner through setup-bazel's remote download of them, so a pack target's tarballs are under `test.outputs` whether the result ran or was reused.

### Native evidence readers

`tools/bazelci/bep.Read` and `ReadFile` return no usable stream on a parse or read error.
The artifact-pair readers, `Bundle`, `bazel-cache ran`, uploads and daily comparisons keep that strict behavior, including refusal of a cut compact log or files from two invocations.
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
It never closes shared process stdin; it stops and joins its owned control-readiness worker on return.
Control stdin must be a readiness-capable file descriptor (normally a pipe or terminal), a regular file, or `/dev/null`.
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
A go-modules miss restores nothing in its place, and no job restores the retired go-notices family (#the-go-module-cache).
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
The boundary target uses the verified `golangci_lint` release archive from `.github/ci-tools.yaml`, not a source build in this host module cache.
Its declared `@go_modules` preparation supplies the Go sources and dependencies the boundary analysis reads.
One entry serves both architectures: a module's files are the same on each.
A run that finds neither the go-modules key nor its prefix restores nothing in its place: its host go fetches each module it lacks through GOPROXY and checks it against the source go.sum files.
setup-bazel restores no entry of the retired go-notices family, which no workflow fills, and rule 14 of `.github/scripts/check-workflow-files.sh` refuses a restore of a family no save writes ([Why a lookup's save takes the lookup's key](#why-a-lookups-save-takes-the-lookups-key)).

### The Bun install cache

`MODULE.bazel#bun_install` runs `bun install --frozen-lockfile --ignore-scripts --cache-dir=/tmp/legion-bazel/bun-cache` and keeps the cache (Bun 1.4.4 takes `BUN_INSTALL_CACHE_DIR` over `--cache-dir`, so the rule sets both to that path), and the release builds read it through `--action_env=BUN_INSTALL_CACHE_DIR`, which setup-bazel sets to the same path.
The bun-cache job fills it from nothing on each architecture, whose optional packages are its own: `bazel fetch --repo=@bun_deps`, the root `bun.lock`, then each pinned release's `bun.lock` with the same Bun.
This is the plan's departure 1: Bun reads no tarball Bazel's downloader fetched, and the installed `node_modules` is read at run time and is no action input.

## The cache footprint on main and the storage limit

The repository's Actions cache limit is 50 GB, set at the repository and at the organization, and GitHub evicts an entry no run has read for 7 days.
What `main` holds against it:

- The families that are not Bazel's came to about 18.6 GB in 114 entries (`gh cache list --ref refs/heads/main --limit 1000`), before ci-caches.yaml stopped filling every Go family but go-envoy and go-envoy-test.
  The largest were `buildkit-blob` (`worker-image.yaml`, about 4.7 GB), and `go-envoy-infra`, `go-notices`, `go-envoy-test` and `go-daemon` (1.8 to 2.9 GB each); dropped families leave main as GitHub evicts them, 7 days after a run last read them.

- Bazel's families came to about 11.6 GB while the fill saved a disk cache for each job and architecture beside one repository cache for each OS and architecture, the 50 entries a cold fill of `ci-caches.yaml` saved, read from `gh cache list`.
  `actions/cache` compresses with `zstdmt`, level 3 and no long-distance matching, which keeps about 0.26 of a Bazel disk cache's `du` and about 0.84 of a repository cache's; an estimate from each job's `du` at those ratios gave 15 GB.
  One repository cache for each job, in place of one for each OS and architecture, would add about 7 GB.
  With the disk caches gone ([The Bazel caches](#the-bazel-caches)), the two repository cache entries, about 0.46 GB, are what is left of them.

- So `main` held about 31.3 GB that runs read, and without the disk caches it holds about 19.1 GB, the sum of the two figures above (not read again since).

That leaves no steady 30.9 GB of free room:

- A push to `main` saves its new entries before the old ones go: the two remaining Go fills total about 1.65 GB from the recorded go-envoy-test sizes of 690 and 708 MB and go-envoy sizes of 123 and 130 MB, plus about 0.46 GB for the Bazel repository caches; `refill-superseded` and `bazel-superseded` delete replaced entries only after the fills end.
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
