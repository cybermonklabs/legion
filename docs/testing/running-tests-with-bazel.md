# Running tests with Bazel

Run a Go test, Bun suite, or shell or Python harness through its Bazel target:

```sh
bazel test //packages/daemon/internal/api:api_test                 # one Go test target
bazel test --config=race //packages/envoy/internal/bus:bus_test    # first bus shard, under the race detector (also --config=e2e, memory, multiprocess, natslive, pulumilive, serverchange, smoke, twobuild)
bazel test //packages/contracts:bun_test //packages/contracts:typecheck  # Bun tests and package scripts
bazel test //bazel/go:go_name_lists_test                            # one shell harness, in its six parts
bazel run //:gazelle                                               # refresh Go BUILD.bazel files after adding, removing, or changing Go files or imports
bazel/test-inventory.sh                                            # check every tracked test file belongs to a Bazel test target, and the Go test name lists (bazel/go/go_name_lists.py)
```

Use [the daemon Go build Job](../../scripts/e2e/docs/daemon-go-job.md) to run a named Go test on the build cluster, including tests that need private inputs, unpushed commits or the worker image.

For a named Dispatch API test with its Bazel PostgreSQL fixture, use [the launcher's API test command](gos-package-deadline.md).

The GitHub `ci` job runs on pull requests and on the merge bot's staging pushes.
It builds affected targets and runs affected small tests, using Bazel's target graph and Sky Query's build-file loading edges.
Separately, the deployment runs `bazel test //...` and publishes `legion/full-suite` on the tested commit.
Bazel reuses results where every declared input matches.

The Linux helper in `tools/ci-retire` retires completed temporary inventory and selector work without changing the trusted checkout, caches or completion records.
It records an inventory's original raw Bazel workspace, output base and server only when that inventory invokes raw Bazel.
When no outer raw invocation occurs, it removes the validated temporary source and scratch without starting Bazel to query or expunge an output base.
The selector's batch output needs no live server, but its registered source and output identities still need to match before removal.
Cleanup refuses uncertain ownership or a live owned process.
The command exits with the first eligible failure it observes: a signal, the work's exit, a terminal setup failure or a cleanup failure.
A stored initialization or registration refusal becomes eligible when the lifetime adopts it after work has completed.
Settlement covers the command's own session.
Cleanup stops the inventory's own server.
Callers must keep detached readers and nested servers' files outside the scratch being retired.
Server registration has a five-second acceptance and Git-command deadline.
The registry validates one registration at a time, and waiting for another validation counts against that deadline.
A claimed registration finishes its reads before its caller can begin cleanup; that deadline does not make synchronous filesystem reads interruptible.

What a test needs beyond `bazel test --config=ci` is an attribute of its target: `race = "on"`, a Go build tag (`gotags`, or `go_tagged_test`), a `deadline`, and the variables it reads in `env_inherit`, as the top of `.bazelrc` says.
On Linux, when Go needs an external linker, it uses the pinned Zig toolchain.
Go links do not build the C++ standard library unless a dependency requests it explicitly with `-lc++`.
This keeps Go's small linker feature probes from compiling an unused C++ runtime in each fresh sandbox.

A test runs under its own `HOME`.
A cacheable test under `--config=ci` starts with a fixed `PATH` and declares the managed programs it runs in `tools`.
The launcher reserves managed program names so that a missing declaration fails even when the runner has that program installed.
The test wrapper then puts the declared runfiles first on `PATH`.
`LEGION_PLATFORM` keys the system programs permitted outside the declared tools.
An external test can inherit the caller's `PATH`, since Bazel does not reuse its result.
In a developer run, the launcher removes directories of mise shims because the shims would read the caller's configuration from the sandbox and refuse it.

Go package builds run the standard vet analyzers through rules_go's `nogo` validation; non-race builds also apply Envoy's code rules to the Envoy module.
The daemon's PostgreSQL gate census and its tree-barrier census also run as per-package `nogo` analyzers (`pggatewalk`, `barriercensus`).
`//packages/daemon/internal/platform/pg:pg_gate_walk_test` runs its PostgreSQL assertions and checks a receipt that depends on those package validations; `//packages/daemon/internal/daemon/barriercensus:barriercensus_test` checks the barrier census's receipt.
Each receipt names its analyzer and the packages whose validations it requires (`bazel/go/nogo_receipt.bzl`).
An uncached test run does not recompile Go packages to read their type information.
The supplemental vet tests, such as `//packages/envoy:go_vet_linux` and `//packages/envoy:code_rules_vet`, fail on findings from the package builds for their platform and build tags.
`//packages/envoy:code_rules_vet_tag_sets` checks that the configured tag sets cover the Linux builds reported by `bazel/go/go_build_tags.py`.
On shared development boxes, use the [Envoy development recipe](../../packages/envoy/README.md#development) for a direct code-rule vet that reuses Go's build cache without hiding changes in build-excluded files.
Each Bazel package that holds Go files or a `go_sleeps.txt` has a small `:go_sleep_test` target (`packages/envoy/internal/lint/testsleep/defs.bzl`).
It checks the package's test files, regardless of build tags or module, against the allowed sleeps in `go_sleeps.txt` beside `BUILD.bazel`.
After removing a listed sleep, run `sleeplist prune -root <checkout>` (`packages/envoy/internal/lint/testsleep/sleeplist`) and commit the updated lists.
`//packages/envoy/internal/lint/testsleep:testsleep_test` checks the lists (`//:go_sleeps_tree`) and `seed.txt` against the change base and reports the counts for each category at the base and the head.
To compare locally, pass `--repo_env=LEGION_BASE_SHA=<commit>`; pull-request CI passes the merge base.
To inspect the base's files, use `bash bazel/change-base.sh <checkout> <commit> <out> <path>...`.
Without a base, the test checks against the seed alone unless the configuration requires a base.

Dispatch tests that use `storetest` compare each server statement sent as `dispatch_app` with the owner's index searches when the test process ends.
The check keeps batch members and transaction statements, excludes owner-role work, and fails the process when a required search is lost or cannot be proved.
A statement whose every sender lies in a `_test.go` file or in `storetest` is not judged at process end and is counted in the summary line as `N sent by tests alone`; if a production file also sends the same SQL text, the production sender's text, place and arguments are judged.
A production function called from a test counts as a server sender from its production source file, including when a `_test.go` `Queryer` or `Tx` wrapper forwards its `Exec`, `Query`, `QueryRow` or `SendBatch` call.
A direct read or write of a table whose request policy is `false` also fails, including when `dispatch_app` privileges on that table are revoked, unless its sending function has a documented server-table use.
Schema-constrained one-row tables are reported separately; other protected tables must have enough seeded rows to distinguish a lookup from a whole read.
The sixteen controls calibrate plans and closed-table detection, not the bodies of owner-run functions.
The summary line names the PostgreSQL version, which a Bazel run takes from `bazel/postgres/extensions.bzl`.
PostgreSQL 18.7 drops an index condition that applies a leaky function to a value from an outer query ([CVE-2026-116327](https://www.postgresql.org/docs/release/18.7/)).
An older server keeps it and would hide the loss, so there the check at process end judges nothing, writes no evidence and says so.
Each security-definer function of schema `public` executable by `dispatch_app` that is not a trigger and reaches a protected table is proved once by its listed calls in `storetest` (`TestEveryRequestOwnerFunctionFindsItsRowsByIndex`), with at least 100 seeded rows per non-singleton reached table and sequential scans disabled.
At process end, a listed owner-run function still fails on a whole read or an execution error, defers only `found no row`, `also reads the table itself`, dynamic SQL and a whole read beside another function of the statement that `indexExceptions` lets read that table whole to its catalogue proof (counted as `N proved by the function catalogue`), and an unlisted owner-run function fails by name.
A call finds a row when an index scan fetches a live row (`idx_tup_fetch`), with index-only scans off for the calls: the entries that an index returns (`idx_tup_read`) include those of rows that an earlier proof rolled back.
A name that stands only in a string literal counts as a reached table or function only where a reached function builds SQL.
A body of language `sql` is parsed, so a parameter that has the name of a table is no reached table.
A whole read that `indexExceptions` names by its table and its function, with a reason and the bound of the table's size, is no fault at process end or in the catalogue proof.
The report names the paths it cannot observe, including triggers, policy-only calls and separate server processes.

Set `TEST_INDEX_EVIDENCE_DIR` to retain each process-end judgement in `process.json` and each explicit `LostIndexes` judgement in `test-<n>.json`, under a unique process directory.
The directory has mode `0700` and its files `0600`, because the evidence includes captured function arguments beside SQL, routes, plans, row counts, settings, scan counters and faults.
An evidence directory, encoding or write failure fails the check.
Without the variable, the check writes no evidence file.

Run `bazel run //:gazelle` whenever a Go change adds or removes a file or changes imports.
The target `//:gazelle_test` fails on drift; `bazel/test-inventory.sh` checks test source coverage.
Every package calls `all_files()` in `bazel/go/defs.bzl` to declare its own files.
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

[List the tests an edit reaches and find their measured durations](bazel-edit-impact.md).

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
After the top-level test function returns, the check excludes waits for a `-test.parallel` slot when it can tell that no subtest is running.
For a Dispatch test process slot, the check subtracts the measured time in which every running test of the case was waiting in `slotwait.ForSlot` (`//packages/envoy/testwait/slotwait`, visible only to the Dispatch command's tests and the case-cap fixture), and names that wait with the seconds left.
A parent outside `slotwait.ForSlot` counts as waiting only after a parallel subtest that the converter can identify as its child starts.
The check can still charge some queue time when Go's reported duration does not show which part was process waiting and which part was work.
Work the test starts in other goroutines or processes can continue during either kind of wait without being counted.
The clock can overcount overlapping work in nested tests when it cannot determine when cleanup ran.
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
For a target configured with `shards`, ask its checker for the case's exact name using the same Bazel configuration as the test:

```sh
bazel test --test_output=all --test_arg=--case=TestEveryGitHubCallerCountsUnderItsOwnKind \
  //packages/envoy/cmd/dispatch:dispatch_test_shards_test
```

The checker lists the built binary without running the cases, verifies the partition, and fails if no shard lists that name.
Use the reported one-based number: shard 1 is `dispatch_test`; shard N is `dispatch_test_shard_N` for N greater than 1.

Remove stale rows when deleting statically enumerated cases.
The graph can reject an exception for a missing static registration, but it does not infer deletion of a computed registration.

## What a test's deadline does when it passes

[Set and diagnose a Bazel test deadline](bazel-test-deadlines.md).

## Tests that start containers

[Declare the images and sandbox requirements for container tests](bazel-test-containers.md).

## Declared tools and service inputs

[Declare tools and other runtime inputs for a Bazel test](bazel-test-tools.md).

## Benchmarks a gate reads

[Run the benchmarks a verification check reads](bazel-test-benchmarks.md).
