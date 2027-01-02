# Running tests with Bazel

Run a Go test, Bun suite, or shell or Python harness through its Bazel target:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test, every part of it
bazel test --config=race //packages/envoy/internal/bus:bus_test_shard_1  # its first shard alone, under the race detector (also --config=e2e, memory, multiprocess, natslive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //bazel/go:go_name_lists_test                            # one shell harness, in its four parts
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target, and the Go test name lists (bazel/go/go_name_lists.py)
```

A Go test with `shards` is the suite of everything made from it: its shards `<test>_shard_1` to `<test>_shard_<n>`, each `go_test_part` and `go_tagged_test` of it, and the other targets that run tests which it skips.
So a pass of `<test>` is a pass of the whole test.
The suite leaves out a `manual` part, which runs only by its own name: `gcp_hubkind_test` in `packages/envoy/infra/gcp`, and each `on_request_test` under `packages/envoy/internal/dispatch/api/tests`.
A part is in the suite by its tag `part-of:<test>`.
`go_test_part` and `go_tagged_test` give it, and another rule takes it from `part_of("<test>")` of `bazel/go/test_pipeline.bzl`.

To run one test by its name, give the filter to one shard, such as `<test>_shard_1`: with a filter, each shard selects from the whole test binary.
The suite would start each of its parts for that one test.

A Go test that other targets are made from has `shards`, with `shards = 1` where one target runs its own tests.
A part that other parts are made from, such as `gcp_natslive_test`, needs no `shards`: its parts are in the suite of the Go test that it is made from, here `gcp_test`.
So the name of a part is that part's own tests alone.

Use [the daemon Go build Job](../../scripts/e2e/docs/daemon-go-job.md) to run a named Go test on the build cluster, including tests that need private inputs, unpushed commits or the worker image.

For a named Dispatch API test with its Bazel PostgreSQL fixture, use [the launcher's API test command](gos-package-deadline.md).

The GitHub `ci` job runs on pull requests and on the merge bot's staging pushes.
On a pull request it tests the head merged into its base branch, and runs the small, non-manual tests of each changed Bazel package that the comparison base's `.github/scripts/ci-required.py` selects.
On a staging push it builds affected targets and runs affected small tests, using Bazel's target graph and Sky Query's build-file loading edges.
On a pull request, the selector also lists the checks that `CONTRIBUTING.md`, under "Pull requests and merging", says it adds to every pull request.
The `Main cache` workflow runs on pushes to `main`, where a newer push can replace a run that waits.
It builds the targets that the changes reach since the newest passing run on its first-parent history that has the test inventory's inputs, and runs their small tests.
It selects all targets instead when it finds no such run, when that run's commit has no `MODULE.bazel` or another Bazel version, or when the changes touch shared Bazel configuration.
The shards of the tests in the runner-bound list of `.github/scripts/ci-larger-parts.py` run at every size.
Separately, the deployment runs [the full suite](../deployment.md#the-full-run-of-main) on `main`.
Bazel reuses results where every declared input matches.
By default, `linux-sandbox` passes through the machine's `/etc/hosts` and `/etc/resolv.conf` without including their contents in the test's cache key, so machines with different copies can share a cached result.
With `--nosandbox_default_allow_network`, `linux-sandbox` gives actions without `requires-network` only loopback, so they cannot reach external nameservers listed in `/etc/resolv.conf`.
`processwrapper-sandbox` does not isolate the network.

What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
A target's `gotags` reach a third-party package only if the tag selects files of the standard library, as `netgo` does, or if `_THIRD_PARTY_TAGS` in [`rules_go-control-patch-config.patch`](../../bazel/patches/rules_go-control-patch-config.patch) lists it, as it lists `pgquery_cgo`.
For every other tag in `gotags`, all targets share one build of each third-party package, compiled as if the tag were not set.
`race` always reaches third-party packages.
A package is third-party if its import path starts with none of that patch's `_MAIN_IMPORTPATHS`.
Gazelle also leaves out a module's files that need a tag such as `pgquery_cgo`, unless a `go_deps.gazelle_override` in `MODULE.bazel` gives that module the directive `gazelle:build_tags <tag>`; no module has one today.

The cipher and broker time-unit test binaries set a link-time string with `x_defs` instead of propagating a Go tag to their dependencies.
Host Go builds select the same hook with `cipher_test_time_unit`, and the Bazel vet matrix keeps checking those tagged sources.
The backoff test binary still uses `cipher_test_backoff` because it selects hooks in its Go dependencies.

On Linux, when Go needs an external linker, it uses the pinned Zig toolchain.
Final Go links do not build the C++ standard library unless a dependency requests it explicitly with `-lc++`.
This keeps Go's small linker feature probes from compiling an unused C++ runtime in each fresh sandbox.
The PostgreSQL query parser and the 1Password SDK bridge also omit that runtime from their Linux cgo import probes, which link only C code.
The WebAssembly parser uses the PostgreSQL protocol buffer types without linking the native parser.
The daemon's SQL checker imports the native parser directly.

A test runs under its own `HOME`.
With `--config=ci`, a test starts with a fixed `PATH` by default and declares the managed programs it runs in `tools`.
The launcher shadows the names listed in `bazel/sh/test-path.sh` when it finds them on the system path.
The test wrapper then puts the declared runfiles first on `PATH`.
`LEGION_PLATFORM` keys the system programs permitted outside the declared tools.
In a developer run, the launcher removes directories of mise shims because the shims would read the caller's configuration from the sandbox and refuse it.

Go package builds run the standard vet analyzers through rules_go's `nogo` validation.
`//packages/daemon/internal/platform/pg/gatewalk:gatewalk_test` reads the daemon's non-test source by syntax and fails on each use that opens the database, or writes past the leader gate, and that its list does not hold.
The supplemental vet tests, such as `//packages/envoy:go_vet_linux` and `//packages/envoy:go_vet_darwin`, fail on findings from the package builds for their platform and build tags.
`//packages/envoy:go_vet_linux_tag_sets` checks, with `bazel/go/go_build_tags.py` and `go list`, that the tag sets read off the module's declarations and build constraints (`bazel/go/vet_tags_repository.bzl`) build every file some choice of its tags builds for Linux.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports.
The target `//:gazelle_test` fails on drift; `bazel/test-inventory.sh` checks test source coverage.
Every package calls `all_files()` in `bazel/go/all_files.bzl` to declare its own files.
Gazelle's Go rules call it; hand-written BUILD files call it directly.
A target that reads a directory tree uses a flat group declared with `workspace_sources()` at the tree's root.
The group joins only the per-package filegroups for the files it reads.
Every test target declares its non-source reads in `data`.
A Bun target copies its declared files into `$TEST_TMPDIR` and links to the declared outputs of the frozen install, `@bun_checkout//:store`.
A target that requires dependencies to resolve inside the copy extracts the same archive there.
Bun build inputs can be read-only, and a staged copy can keep those permissions.
A fixture can derive a changed file by creating it in the build's own staging directory instead of reopening a staged input.

When `with-tools.sh` or `bazel run //bazel/tools:publish_bun_checkout` publishes the frozen install on Linux, it locks the checkout directory itself, so publishers sharing a checkout take turns without a lock file or write access to the checkout's parent.
The publisher stages missing install members in an ignored `.bun-checkout.*` directory at the checkout root so it can rename them into place on the same filesystem.

Targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
A Go test gets no package files by default.
List the files it opens at runtime in `data`, including any Go source it reads as text.
A tagged test still gets the local Go test sources that its tag selector scans.
Declare any other file the test opens, such as an adjacent extract or the package's `BUILD.bazel`, in that target's `data`.
An edit to an undeclared file does not invalidate the test; an edit to the test's own attributes, such as its arguments, dependencies or data, still does.
A test that lists its working directory should look for the files it actually reads, such as `filepath.Glob("*.go")` when it examines Go sources, and declare that same set in `data`.
For a Bun or shell test that invokes the declared Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that reads the source files of a package of another module names its import path in `external_importpaths` of a `go_srcs` whose deps build with it, and finds the files through `$(rlocationpaths)` in its `env`, so it reads no module cache.
A test that needs a build of this repository's Go code that no `go_binary` gives (one with files edited, say) takes it as data from the build graph, not by running `go` itself.
Where the change leaves what importers of the package compile against as it was (another content of an embedded file, a statement added on an existing line of a function the compiler does not inline), link the program again with that one package changed: `link_variant` (`bazel/go/variant.bzl`), as `dispatch_next_release_build` (`packages/envoy/cmd/dispatch/server_variants.bzl`) makes release N+1 for `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`.
A `go build` in an action of its own compiles the whole module from nothing at each change of any of it, minutes of a 4-CPU runner.
`//packages/daemon/cmd/legion:legion_test` takes its standalone commands and compiled Git stand-ins as `go_binary` runfiles, so the test runs no `go build`.
For a direct `go test` of a case that starts one of these programs, set the matching `LEGION_TEST_FIXTURE_*` variable from the rule's `env` to the absolute path of the built executable.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

[The deployment's full run](../deployment.md#the-full-run-of-main) says when it runs `main` with no cached test results.
To run the suite without cached results by hand on a native build pod, use `legion-remote-test.sh --ref <commit> --class build-nosandbox --cpus <n> --mem <limit> --artifacts /work/mainwatch --keep-job --script bazel/full-suite.sh`.
The script passes the pod's cgroup CPU quota and 67% of its memory limit to Bazel.
It stops if the limits are missing or unlimited.
Give it an explicit Bazel label to test the invocation without running the whole suite.

For a `legion-remote-test.sh --bazel` run of about 200 labels, pass `--work-disk 160Gi`.
A build that fills the default 48 GiB loses the pod and every result in it.
To cancel a run, send SIGTERM to the tool's own process and wait for its line `deleted job`: without that line the Job can go on in the cluster.

A `legion-remote-test.sh --bazel` Job does not set `GITHUB_ACTIONS`, and some rows skip, or want another result, where it is not `true`.
So a target can pass in a Job and fail in `ci`.
For a few labels, use `test-target.yaml` ([Run exact Bazel test labels at a fixed commit](../deployment.md#run-exact-bazel-test-labels-at-a-fixed-commit)).
For many, run the Job on a scratch commit whose `.bazelrc` says `--test_env=CI=true` and `--test_env=GITHUB_ACTIONS=true` in `build:ci-test-env`; push it to a backup ref, and never merge it.
A row that then fails and names a missing program or kernel feature shows what the Job lacks, not a fault of the change.

## How many tests an edit reruns

[List the tests an edit reaches and find their measured durations](bazel-edit-impact.md).

## Optional servers for a target

[Declare test-owned PostgreSQL, NATS and SeaweedFS services](bazel-test-services.md).

## Case time caps

Each Bazel Go and Bun test case has a 60-second ceiling unless its public target and case are listed in [`bazel/test-case-exceptions.tsv`](../../bazel/test-case-exceptions.tsv).
Bun enforces any lower native timeout while the case runs; the checker applies the case ceiling to the completed report.
These are safety bounds, not speed targets.

The check names the public target, case, measured seconds, cap and its source.
A target that fails by a cap alone has no `--- FAIL` line: look for `; cap <cap> s` in the last lines of its log.
Before you call the case the change's or `main`'s, run its whole shard at both commits on the same kind of machine.
The case can be in another shard at the other commit: "A case can be in another shard at another commit" below says how to find it.
A case of a `medium` or larger target can be over its cap on `main` while the `ci` and `main-cache` jobs pass, since both run `small` tests alone, apart from `ci`'s `//docs/site:build` on a pull request when the step has the `BUILD_SERVICE` secret and an OIDC token.
`main-cache` has an exception too: the daemon test's shards (`RUNNER_BOUND` in `.github/scripts/ci-larger-parts.py`), which it runs, caps included, in its `runner-bound-K` jobs.
A missing or incomplete runner report fails instead of appearing as a fast test.
If a new case exceeds the cap, shorten its work or split independent assertions; do not add an exception.
Existing exceptions can only tighten.
For a rename or move, remove the old row and use `from` to name `[old_public_target, old_runner, old_case_id]` in the new row, without increasing the cap.

A Go identity is `["TestExample"]` for a top-level test; normal fuzz seeds and runnable examples also count.
Work done by a Go subtest counts toward its parent.
After the top-level test function returns, the check excludes waits for a `-test.parallel` slot when it can tell that no subtest is running.
For a Dispatch test process slot, and for a template that `storetest` makes beside the tests (`storetest.RunBesideFrom`, `storetest.RunFromBeside`), the check subtracts the measured time in which every running test of the case was waiting in `slotwait.ForSlot` (`//packages/envoy/testwait/slotwait`, visible only to the Dispatch command's tests, `storetest` and the case-cap fixture), and names that wait with the seconds left.
A parent outside `slotwait.ForSlot` counts as waiting only after a parallel subtest that the converter can identify as its child starts.
The check can still charge some queue time when Go's reported duration does not show which part was process waiting and which part was work.
Work the test starts in other goroutines or processes can continue during either kind of wait without being counted.
The clock can overcount overlapping work in nested tests when it cannot determine when cleanup ran.
An ordinary Go test writes `casecap/go-cases.jsonl` under its own undeclared outputs.
Runs through the native Go adapter write `casecap/go-<pid>.jsonl` so several runs can report into one output directory without overwriting each other.
A Bun identity is `["path/to/example.test.ts","describe title","row name"]`; each registered table row gets its own limit.
The whole-target limit still bounds `TestMain`, independent suite hooks and service startup.
Shell and Python cases, benchmarks, fuzz campaigns and native developer commands run outside this check.

The check does not prevent Go tests from writing forged runner frames to standard output.
Bun's static timeout check does not see unimported global test registrations; their runtime case cap still applies.
A plain shell test that invokes a Go fixture binary directly has only its whole-target time limit.

`bazel/test-inventory.sh` compares the list with the trusted change base and with the targets' declarations.
When lowering or removing an exception, update the public test's `case_caps` fragment at `bazel/casecap/fragments/<package>/<target>.tsv` at the same time.
If its last row is gone, remove the fragment and the declaration.
The central list is not a test input, and one case-cap edit does not change unrelated tests' declared inputs.
A test split into public shards or parts named `<target>_shard_<n>` keeps one set of rows and one fragment under `<target>`, which every shard declares: a case keeps its cap in whichever shard runs it, and a row is stale only when no shard of `<target>` has the case.
The exception's `from` field records where its cap came from, not where the case runs now.

To locate a `Test…` function in a sharded Go suite, find its one-based line number in `test.outputs/declared-tests.txt` from an unfiltered shard at that commit.
The one-based shard number is `((line_number - 1) % shards) + 1`, where `shards` is the suite's count in `BUILD.bazel`.
Each shard receives the full list of `Fuzz…` and `Example…` functions.
Shard N is the target `<target>_shard_N`, such as `dispatch_test_shard_1`.
The test's own log counts from 0, so `wrapper.sh: shard 13 of 48` is `_shard_14`.
`declared-tests.txt` includes cases the wrapper excludes with `-test.skip`.
Where a `go_test_part` takes those cases, run them under that part instead.
For example, the shards of `sandbox_test` skip the cases that `sandbox_postgres_test` runs.
`bazel query 'tests(//packages/envoy/cmd/dispatch:all)'` lists the shards and the package's other tests, such as `dispatch_memory_test`.

A case can be in another shard at another commit.
The shards take the tests by their place in the binary's list, so one test added before a case moves the case to the next shard.
Two tests that share a fixture of their process, such as a stored copy of `memorySnapshot`, therefore share it only while they fall in the same shard.
Where a test that makes the fixture itself takes too long, name both in one target of their own, so that the fixture is made once whatever tests come before them.
To compare a slow or failing test at two commits, compare the unfiltered runs of the shard that contains it at each commit.

Remove stale rows when deleting statically enumerated cases.
A Go row of a changed test whose case no tracked `*_test.go` declares fails the inventory check, and `python3 bazel/casecap/prune_stale.py` removes each such row and its cap fragment line.
This holds for a custom rig too, such as a target that builds its binary with `go test -c`: no census says which cases it runs, so the check takes the cases that the tracked test files the rule graph gives it declare, through a `go_srcs` or a `rig_binaries` too.
A row of the rig whose case none of them declares, but another tracked test file does, warns; a rig that the graph gives no test file may run any case that a tracked test file declares.
The Go census (`bazel/casecap/census/main.go -declared`) parses each tracked test file of the working tree for those cases, whatever its build constraint, and takes a case as the pinned rules_go test main or `go test` does: a name in a string or a comment is no case, and neither is a func that returns a value.
`go test` also takes a func with an empty result list, and a parameter whose type names `testing.T` or `testing.F` other than through the file's own import of `testing`; the rules_go test main takes a parameter `*X.T` or `*X.F` after `Test` or `Fuzz` with no result list, whatever letter follows and whatever type parameters the func has.
`go test` also takes a generic `TestMain` with a parameter `*T` as a test, where `T` can be its type parameter.
Go 1.27.5 stops with an internal compiler error on a generated main that lists a generic func, but a compiler that instantiates the func would run it, so each such func is a case too.
Some capped targets build their test binary with `go test -c`, so each of these is a case too.
Under a dot import of `testing` such a parameter is a case.
Otherwise the census reads nothing but the test file, since `go test` can build any Go file of the directory that it is given, whatever its build constraint, and a Bazel target names its own sources and the packages it imports.
Such a parameter is a case in a file that a `//go:build` or `+build` line, or a GOOS or GOARCH at the end of its name, can leave out of a build, and elsewhere unless the file itself shows that its type is not `testing.T` or `testing.F`: a type that the file defines, a name that it declares as a value, an alias chain in the file that ends at a type literal or at another type of `testing`, or a qualifier that names no import of the file.
A name that the file does not declare counts, such as `T` from `type T = testing.T` in another file, or `int`, which another file of the package can declare, and so does another package's type: a row can stay for a case that no build runs, but never goes for a case that a build runs.
A file whose name starts with a dot, or with `_` other than `_cgo`, is not read, since neither `go build` nor the rules_go builder compiles it; the rules_go builder compiles a `_cgo` source whatever its build constraint.
The check that a reused name cannot keep a stale row's cap reads the case names that the comparison base declares in the target's package and in its census test files.
For a custom rig it reads, with the census, the test files at the comparison base in each directory of a file that the graph gives the target of the row, or of its `from` row: in the target's package when the change deletes that target, and in every directory when the graph gives it no test file.
The command reads the table with the inventory's parser and changes nothing when that parser rejects the table.
It also changes nothing when a path to the table or a fragment passes through a symbolic link, when a fragment of a target with a stale row is neither exactly the lines of that target's rows in the table nor those lines without the stale rows, when a file it must write is not writable, or when a tracked test file whose name the census reads is outside a sparse checkout or does not parse.
It changes nothing, too, when removing the rows would leave a fragment empty; then remove the fragment and its cap from the target by hand.
It writes each new file beside its path before it replaces any, and puts each old file back if a replacement fails.
An old file that cannot go back stays beside its path under a name that the error gives.
It replaces the table last, so after a failed replacement the table keeps the stale rows for the next run to remove.
Without an explicit run filter, a tag-selected Go census accepts the tag alone or `tag && testhooks`.
The actual build tags and skip filter still apply.
The graph can reject an exception for a missing static registration, but it does not infer deletion of a computed registration.

## What a test's deadline does when it passes

[Set and diagnose a Bazel test deadline](bazel-test-deadlines.md).

## Tests that start containers

[Declare the images and sandbox requirements for container tests](bazel-test-containers.md).

## Declared tools and service inputs

[Declare tools and other runtime inputs for a Bazel test](bazel-test-tools.md).

## Benchmarks a gate reads

[Run the benchmarks a verification check reads](bazel-test-benchmarks.md).
