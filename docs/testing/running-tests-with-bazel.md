# Running tests with Bazel

Every modelled Go test, Bun suite, and shell or Python harness has a Bazel target in the `BUILD.bazel` beside its code, and CI selects and runs them through Bazel alongside plain `go test` and `bun test`:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # first bus shard, under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //.github/scripts:check_workflow_files_test             # one shell harness
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target
```

For a pushed public commit, [run named Go tests on GitHub Actions](../../scripts/e2e/docs/github-hosted-runner.md#named-go-tests).
Use [the daemon Go build Job](../../scripts/e2e/docs/daemon-go-job.md) for private inputs, unpushed commits, or worker-image tests.

CI chooses its tests from the Bazel graph alone; no other list of targets exists.
The `targets` job of `.github/workflows/ci.yaml` runs `.github/scripts/ci-targets/targets.py`, which selects on a pull request the tests bazel-diff finds the change reaches (every test where the change edits a file a run of `ci.yaml` executes, an option line of `.bazelrc`, or the program every test runs under, below).
It selects every test on a merge group, the merge train, the merge bot's staging push, a schedule or a dispatch of `main` that names no job, less those tagged `merge-group-excluded` on all but a schedule; the named job's class on a dispatch that names one; and the tests tagged `release-comparison` on a release dispatch.
Every route leaves out the tests tagged `ci-shared-image` or `graph-audit`, and Bazel's test cache answers each cacheable test whose inputs did not change.
A pull request also leaves out the reached tests whose timeout is long or eternal, those tagged `external` and those that read the listener image, which the merge group or the train runs (`pull_request_left_out` in [`.github/scripts/ci-targets/targets.py`](../../.github/scripts/ci-targets/targets.py)).
A test's tags give its class: `browser`, then `x86_64`, and arm64 for a test with neither; the job `test-<class>` runs the class's tests, spread over its legs.
What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
A test runs under its own `HOME`.
A cacheable test under `--config=ci` starts with a fixed `PATH` and declares the managed programs it runs in `tools`.
The launcher reserves managed program names so that a missing declaration fails even when the runner has that program installed.
The test wrapper then puts the declared runfiles first on `PATH`.
`LEGION_PLATFORM` keys the system programs permitted outside the declared tools.
An external test can inherit the caller's `PATH`, since Bazel does not reuse its result.
In a developer run, the launcher removes directories of mise shims because the shims would read the caller's configuration from the sandbox and refuse it.
Before it changes `PATH`, the launcher exports the end of the test's Bazel timeout, `LEGION_TEST_END` in epoch seconds, where no value is set yet ([What a Bun test's waits end by under Bazel](#what-a-bun-tests-waits-end-by-under-bazel)).

Go package builds run the standard vet analyzers through rules_go's `nogo` validation; non-race builds also apply Envoy's code rules to the Envoy module.
The daemon's PostgreSQL gate census and its tree-barrier census also run as per-package `nogo` analyzers (`pggatewalk`, `barriercensus`).
`//packages/daemon/internal/platform/pg:pg_gate_walk_test` runs its PostgreSQL assertions and checks a receipt that depends on those package validations; `//packages/daemon/internal/daemon/barriercensus:barriercensus_test` checks the barrier census's receipt.
Each receipt names its analyzer and the packages whose validations it requires (`bazel/go/nogo_receipt.bzl`).
An uncached test run does not recompile Go packages to read their type information.
The supplemental vet tests, such as `//packages/envoy:go_vet_linux` and `//packages/envoy:code_rules_vet`, fail on findings from the package builds for their platform and build tags.
`//packages/envoy:code_rules_vet_tag_sets` checks that the configured tag sets cover the Linux builds reported by `.github/scripts/go_build_tags.py`.
On shared development boxes, use the [Envoy development recipe](../../packages/envoy/README.md#development) for a direct code-rule vet that reuses Go's build cache without hiding changes in build-excluded files.
Each Bazel package that holds a Go file, in its own directory or in a subdirectory with no `BUILD.bazel`, or a `go_sleeps.txt`, has a `small` test `:go_sleep_test` (`packages/envoy/internal/lint/testsleep/defs.bzl`), which runs the sleep rule of the Go tests over the package's test files, whatever their build tags and module, against the package's own `go_sleeps.txt`, the list of the real-clock sleeps that stay, beside its `BUILD.bazel`; a change that removes sleeps runs `sleeplist prune -root <checkout>` (`packages/envoy/internal/lint/testsleep/sleeplist`), which lowers or deletes their lines, and commits the lists it rewrote; `//packages/envoy/internal/lint/testsleep:testsleep_test` holds every list (`//:go_sleeps_tree`) and `seed.txt` to their form and to the lists and seed at `LEGION_BASE_SHA` (pass `--repo_env=LEGION_BASE_SHA=<commit>`), ends its result with the base state and each category's lines and sleeps at the base and the head, and with no base judges the lists against the seed alone.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports:
the target `//:gazelle_test` fails on drift, and `.github/scripts/graph-checks.sh` runs `bazel/test-inventory.sh` once in each run that selects tests.
Every package calls `all_files()` in `bazel/go/defs.bzl` to declare its own files.
Gazelle's Go rules call it; hand-written BUILD files call it directly.
A target that reads a directory tree uses a flat group declared with `workspace_sources()` at the tree's root.
The group joins only the per-package filegroups for the files it reads.
Every test target declares its non-source reads in `data`.
A Bun target copies its declared files into `$TEST_TMPDIR` and links to the declared outputs of the frozen install, `@bun_checkout//:store`.
A target that requires dependencies to resolve inside the copy extracts the same archive there.

When `with-tools.sh` or `bazel run //bazel/tools:publish_bun_checkout` publishes the frozen install on Linux, it locks the checkout directory itself, so publishers sharing a checkout take turns without a lock file or write access to the checkout's parent.
The publisher stages missing install members in an ignored `.bun-checkout.*` directory at the checkout root so it can rename them into place on the same filesystem.

Targets that cannot run sandboxed carry `tags = ["no-sandbox"]` (and `requires-network` where they pull) and still list all inputs in `data`.
A Go test's default `test_files` are the package's `.go` files and the files under its `testdata/` directory (`bazel/go/defs.bzl`).
Set `package_test_files = False` when the target's `data` names all the files it opens.
A tagged test still gets the local Go test sources that its tag selector scans.
Declare any other file the test opens, such as an adjacent extract or the package's `BUILD.bazel`, in that target's `data`.
An edit to an undeclared file does not invalidate the test; an edit to the test's own attributes, such as its arguments, dependencies or data, still does.
One that lists the directory it runs in lists only the files it reads (`filepath.Glob("*.go")` for its Go files, which `test_files` holds), since a listing of everything would see fewer files there and could pass having read less.
For a Bun or shell test that invokes the host Go tool, use `go_srcs` (`bazel/go/srcs.bzl`) for its repository sources.
Include its overlay sources and `//:go_work` in the test's `data` too.
A test that reads the source files of a package of another module names its import path in `external_importpaths` of a `go_srcs` whose deps build with it, and finds the files through `$(rlocationpaths)` in its `env`, so it reads no module cache.
A test that invokes the host `go` and inherits CI's `GOCACHE` needs `no-sandbox` when that cache is outside the sandbox's writable directories.
A test that needs a build of this repository's Go code that no `go_binary` gives (one with files edited, say) takes it as data from a build action, not by running `go` itself: build it once in an action from a `go_source_tree` (`bazel/go/srcs.bzl`) with the declared SDK and `@go_module_proxy`, as `dispatch_next_release_build` (`packages/envoy/scripts/defs.bzl`) builds release N+1 for `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`.
`//packages/daemon/cmd/legion:legion_test` takes its standalone commands and compiled Git stand-ins as `go_binary` runfiles, so the test runs no `go build`.
For a direct `go test` of a case that starts one of these programs, set the matching `LEGION_TEST_FIXTURE_*` variable from the rule's `env` to the absolute path of the built executable.
The worker image carries Bazel:
`bazel` and `bazelisk` on its `PATH` are the bazelisk of the `bazelisk` row of `.github/ci-tools.yaml`, and its `~/.bazeliskrc` points bazelisk at `/opt/bazelisk`, which holds the Bazel `.bazelversion` pins, so bazelisk runs that version with no download.
A Bazel at another version is not there and cannot be downloaded there:
set `BAZELISK_HOME` to a directory of your own under `$TMPDIR` for it.
In a Legion pod, pass `--output_user_root="$TMPDIR/bazel" --host_jvm_args=-Xmx1536m` and `--jobs=2 --local_test_jobs=1 --local_resources=cpu=2 --local_resources=memory=2048` on single targets and run `bazel shutdown` when done (`packages/daemon/internal/prompts/roles/pod.md`).

For an uncached full-suite run on a native build pod, use `legion-remote-test.sh --ref <commit> --class build-nosandbox --cpus <n> --mem <limit> --artifacts /work/mainwatch --keep-job --script bazel/full-suite.sh`.
The script passes the pod's cgroup CPU quota and 67% of its memory limit to Bazel.
It stops if the limits are missing or unlimited.
Give it an explicit Bazel label to test the invocation without running the whole suite.

## How many tests an edit reruns

[Count the Bazel tests and measured seconds an edit reaches](bazel-edit-impact.md).

## Optional servers for a target

[Declare test-owned PostgreSQL, NATS and SeaweedFS services](bazel-test-services.md).

## Case time caps

Each Bazel Go and Bun test case has a 60-second ceiling unless its public target and case are listed in [`bazel/test-case-exceptions.tsv`](../../bazel/test-case-exceptions.tsv).
Bun enforces any lower native timeout while the case runs; the checker applies the case ceiling to the completed report.
These are safety bounds, not speed targets.

The check names the public target, case, measured seconds, cap and its source.
A missing or incomplete runner report fails instead of appearing as a fast test.
If a new case exceeds the cap, shorten its work or split independent assertions; do not add an exception.
Existing exceptions can only tighten.
For a rename or move, remove the old row and use `from` to name `[old_public_target, old_runner, old_case_id]` in the new row, without increasing the cap.

A Go identity is `["TestExample"]` for a top-level test; normal fuzz seeds and runnable examples also count.
Work done by a Go subtest counts toward its parent.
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
Remove stale rows when deleting statically enumerated cases.
The graph can reject an exception for a missing static registration, but it does not infer deletion of a computed registration.

## What a test's deadline does when it passes

[Set and diagnose a Bazel test deadline](bazel-test-deadlines.md).

## What a Bun test's waits end by under Bazel

`bazel/bun/runner.sh` exports `LEGION_BUN_BUDGET_END_MS`, the end of the test's budget in epoch milliseconds: the end of the test's Bazel timeout less a margin of 5 s, or `deadline.sh`'s `LEGION_DEADLINE_END` where that is earlier.
A `TEST_TIMEOUT`, `LEGION_DEADLINE_END` or `LEGION_TEST_END` that is not whole digits fails the test with exit 2 and a line that names the variable and its value: only Bazel, `deadline.sh` and `test-path.sh` write them.
The end of the timeout is `LEGION_TEST_END`, epoch seconds that `bazel/sh/test-path.sh` (`.bazelrc`'s `--run_under`, the first process of every test) exports where no value is set yet: its start plus Bazel's own `TEST_TIMEOUT`, which rules_itest's svcinit later lowers for a service test by the seconds its servers took to start.
Where that value is empty, the runner counts `TEST_TIMEOUT` from its own start, before its copy, its install and `$BUN_RUNNER_BEFORE`.
It exports the end once, so `bun test`, a script's `bun test` and each `--parallel` worker read one moment.
Each wait of `@legion/test-fixtures/wait`, and `turnsUntil`, ends at the earlier of that end and its row's guard less the guard's margin, and its failure names which of the two it was ([A Bun test waits for its fact, and its command sets its one guard](a-bun-test-waits-for-its-fact-and-its-command-sets-its-one-guard.md)).
A guard that a row sets after `jest.useFakeTimers()` arms its alarm from the fake clock's reading, so that alarm can come after the row's guard; the end of the budget, armed on the real clock, still ends the wait.
Bazel's TERM at `TEST_TIMEOUT` ends a run as a `TIMEOUT` that names no wait, and a small target has 60 s under CI's `--test_timeout=60,300,900,4200`, much less than a guard of several minutes.
The removal of a temporary directory (`@legion/test-fixtures/temporary-directories`), which runs in a hook of no limit, is killed at that end too, and its hook fails naming the directories; a removal that would start after that end does not run, and its hook says so.
Under the row-deadline preload a row still running 1 s after that end fails by its name, whatever it waits on; that second gives a wait that races the end the time to fail first, in its own words.
A row that starts after that end fails at once.
A row blocked in a synchronous call (a `spawnSync` with no timeout, `Atomics.wait`, a loop that never yields) holds Bun's event loop, so nothing in the process can end it, and Bazel's TERM still ends the run as a `TIMEOUT`.

## Tests that start containers

[Declare the images and sandbox requirements for container tests](bazel-test-containers.md).

## Declared tools and service inputs

[Declare tools and other runtime inputs for a Bazel test](bazel-test-tools.md).

## Benchmarks a gate reads

[Run the benchmarks a verification check reads](bazel-test-benchmarks.md).
