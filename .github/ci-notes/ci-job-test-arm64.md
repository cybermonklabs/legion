# Notes for test-arm64 and the shared test-leg steps

The `test-arm64` legs, as many as the selection needs and at most 12 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run the untagged machine class selected by `targets`.
The x86_64 and browser jobs reuse the same step bodies through YAML anchors and `.github/scripts/ci-leg.sh`.
Their class-specific preparation is documented in [test-x86_64](ci-job-test-x86_64.md) and [test-browser](ci-job-test-browser.md).

## Manifest validation and preparation

`validate` checks `selection.json`, the leg's part and `base.txt` before running a test.
A missing, malformed or incomplete manifest, wrong run or head, future attempt, a leg number the manifest does not hold, or a differing part fails by name.
An earlier attempt of the same run and head is allowed: GitHub's rerun-failed-jobs can rerun a leg without rerunning `targets`.
A validated empty part runs no tests and passes; the result reader itself refuses an empty requested set.

`restores`, the first step after the selection's download, validates the manifest and writes the step outputs of the leg's own job that `cmd_restores` in `.github/scripts/ci-leg.sh` names. Among them, one a line:

- `buildx`, on which a test-x86_64 leg sets up the image builds' buildx builder: false on the `pull_request` route, as `host-go` is ([which legs restore the host Go caches](ci-caches.md#which-legs-restore-the-host-go-caches)).
- `docker`, on which `setup-bazel` starts the test Docker and the step "Check the test Docker's contract" runs its canary.
- `empty=true` for an empty part whose entry says no `docker`, on which every restore, install and setup step skips, so an empty leg runs only `ci-leg.sh`'s steps, its checkout, its download and its upload.
- `go-envoy-darwin-vet`, on which a test-x86_64 leg restores the envoy module's darwin vet's own build cache only for a part that holds `//packages/envoy:go_vet_darwin` and only where `host-go` is true ([the family](ci-caches.md#what-the-go-envoy-darwin-vet-fill-builds)).
- `go-envoy-infra`, on which the infra restore runs only for a part that holds one of that entry's host-go readers, which `cmd_restores` names, and only where `host-go` is true ([the family](ci-caches.md#the-go-envoy-infra-fill-and-the-hash-in-its-key)).
- `host-go`, on which go-daemon, go-envoy-test and go-envoy-race and the chmods between them run: true where the part holds a label on every route but `pull_request`, whose run executes no external test ([which legs restore the host Go caches](ci-caches.md#which-legs-restore-the-host-go-caches)).

`prepare` installs only what the selected tests need: user-namespace permission, checkout dependencies, tool modules and additional Postgres services; in the x86_64 image leg it builds the listener image for its readers ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
No step condition reads a part file; every other preparation decision stays inside the script.
The arm64 legs restore go-daemon, then go-envoy-test (where `host-go` is true), and the elan home before tests can write them.
All legs use setup-bazel's shared repository cache and R2 remote cache, with no Bazel disk cache or disk-cache fill.
The actual repository-cache and remote-cache behavior is described in [the cache notes](ci-caches.md#the-bazel-caches).

## The build graph for the tests that read it

A test that reads the build graph names `GRAPH_TEST_ENV` of `bazel/staged_graph.bzl` in its `env_inherit`, and its own leg makes the graph.
After Bazel is set up, "Read whether this leg runs a test that reads the build graph" reads the leg's entry in `selection.json` and writes its `graph` output as `true` where `env_inherit` holds `CI_SIZE_GRAPH`, else `false`.
"Write the build graph for this leg's tests that read it" runs only under `if: steps.graph-tests.outputs.graph == 'true'`.
It runs `.github/scripts/ci-graph.sh /tmp/ci-graph.jsonl` and appends what `ci-graph.sh --env /tmp/ci-graph.jsonl` prints to `$GITHUB_ENV`: `CI_SIZE_GRAPH`, `CI_SIZE_TREE_DIGEST` and `CI_SIZE_INPUT_DIGEST`, which the script's header describes.
Every other leg makes no graph, and no job uploads or downloads one.
The path is the same literal on a host runner and in test-browser's container, since each such test inherits it, so it is in the test's key.
The test's harness calls `staged_graph()` of `bazel/staged_graph.py` first: it refuses an unset graph or digest, a digest other than what `ci-graph.sh --env` gives in the test's checkout, and a graph whose tree record names another tree, so a cached result stands only for the tree, the modes and the graph it read.
The query asks for no target's dependencies, so Bazel fetches only the rule repositories that BUILD files load.
A failed graph fails the step before the leg's tests, and the merge bot reads that as a setup failure (`stagingSetupSteps` in `packages/envoy/internal/dispatch/mergebot/staging_recovery.go`), as it reads a failed "Set up Bazel".

## Restore ordering

An extracting cache restore runs before every step that can write a path it restores, including a test or script that starts host Go.
Go extracts module files read-only, so a later restore over them reports `Cannot open: File exists` and is treated as a miss.
A `lookup-only` step extracts nothing and is not subject to that ordering.
The arm64 go-daemon and go-envoy-test restores precede setup-bazel and every module download; the frozen rc passes their fixed cache path to the tests.
A step between them makes the module cache writable, since go-daemon's modules are read-only and the go-envoy-test restore would otherwise read as a miss.

## Declared runtime inputs and the frozen rc

After services start, `service` writes `$RUNNER_TEMP/runtime.bazelrc` once.
`runtime-inputs services` records no service on an arm64 leg: the job's Postgres is read only by `external` tests, so its identity keys no test, and a test's key is the same on every arm64 leg.
The step appends existing pre-freeze collectors and, on arm64, `GOCACHE` at the fixed restored path.
Runner executable and library bytes are declared by `runtime-inputs runner`.
The caller's whole workflow file is not a runtime dependency and is not hashed into test identity.
Target data, tools, arguments and execution configuration remain Bazel inputs.
Uncovered host, browser-payload, Docker/kernel and test-owned service dependencies remain `external`; a declared subset is no proof that those dependencies are covered.

Every collected line must be a `test:ci --<option>=<value>` line and no test environment name may be set twice.
`LEGION_RUN_FUZZ_ITERS` and `LEGION_KEPT_PROPERTY_RUNS`, the reduced counts a developer may set by hand, may not appear in this rc: CI runs every test at its full count.
The service step makes the file read-only and records its SHA-256 in `leg/runtime.bazelrc.sha256`.
Both ordinary and fresh execution use this same frozen configuration.

## Execution, evidence and verdict

`ordinary` runs `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over the exact part.
A dispatch with `fresh: true` adds `--nocache_test_results` without changing selection.
The browser leg can [recover missing cached outputs](ci-job-test-browser.md#browser-evidence-and-shared-state) before the evidence step, without changing the deadline.
The script records Bazel's exit status and continues so evidence can be kept and the verdict can judge the BEP.
`--config=ci` gives Bazel `--keep_going` (`.bazelrc`), so a failed build stops no other target of the part (a failing test never did: `--test_keep_going` is Bazel's default): the targets it does not reach still run, and those it reaches are FAILED TO BUILD. One run reports every failing test, and the verdict still fails the leg on each; a crash or an interrupt still ends the run.

`evidence`, under `!cancelled()`, copies each final result's test.log, test.xml and test.outputs beside `ordinary/bep.json` before the daily run or verdict starts another Bazel invocation.
It writes test-results.jsonl with executed, locally reused or remotely reused provenance.
Each executed result of a Go test becomes test2json events under `ordinary/go-test-events/`, the layout `tools/bazelci/cmd/ci-test-results` reads.
Before Bazel starts, `ordinary` writes that directory's pre-execution ledger: `bazel/invocations.jsonl`, which names the one invocation `<job>-<leg>`, and in `bazel/<job>-<leg>/` the requested labels as `targets.txt` and an empty `executed.jsonl`, so a missing or cut BEP never reads as a run that held nothing.
`evidence` adds a copy of the BEP as `bep.json`, each executed result's events file to `executed.jsonl`, and `go-targets.txt`, the Go results the BEP configured, executed or reused.
A Go result is a `go_test`'s, or a wrapper's whose data holds its ci-inner `go_test`, as a Go `service_test`'s does; a shell `service_test` is not one.
A leg that runs no `bazel test` writes no ledger, and the daily pair's run from nothing keeps its own under `fresh/go-test-events/`.
The upload and `verdict` run under `!cancelled()` too ([the evidence upload](#the-evidence-upload)).
All three run after a failed test step, which is what they are for, but not once the run is cancelled: a run that a newer push replaced keeps nothing anyone reads, and each step it ran would hold the newer run's start (GitHub creates no job of the newer run until the older one ends).
The daily pair's step, on the runs that owe it, runs under `!cancelled()` for the same reason, and with a limit of its own (`daily-timeouts`, [the targets notes](ci-job-targets.md#graph-selection-and-partitioning)), so a full run from nothing after a cut test step still leaves the upload and the verdict their time inside the job's limit.
The test step has a limit of its own, the leg's less its setup and `LEG_TAIL_MINUTES`, and on a run that owes the daily pair less the daily step's limit too (`targets`' output `ordinary-timeouts`, [the targets notes](ci-job-targets.md#graph-selection-and-partitioning)), and ci-leg.sh stops Bazel itself a minute before it.
At the step's limit, and on the run's cancel, GitHub's runner sends the step's shell SIGINT, waits 7.5 s, sends SIGTERM, waits 2.5 s, and then kills that shell alone (`CancelAndKillProcessTree` in actions/runner's `ProcessInvoker.cs`, whose Linux kill is `Process.Kill()` on the one process); it signals no other process, so a Bazel client the shell started would keep its server running the tests, and the verdict's `bazel run` would wait for that server until the job's own limit cut the leg.
In a job container (test-browser) the runner runs the step as `docker exec` and signals only that client on the host, which passes no signal in, so there the signal reaches no process of the step at all.
So ci-leg.sh times the cut itself: its leg's entry in `selection.json` carries `step_minutes`, the step's limit, and a timer in ci-leg.sh sends it SIGUSR1 60 s (`CI_LEG_DEADLINE_MARGIN_SECONDS`) before that limit, counted from ci-leg.sh's own start, which is the step's, since the step runs it with `exec`.
ci-leg.sh runs Bazel in the background and sends the client a SIGINT for each of the first two events, its deadline and the runner's SIGINT and SIGTERM together; each of those only cancels the run, and a third would make the client kill its server hard. The client exits 8, Bazel's interrupted. ci-leg.sh then clears its SIGUSR1 trap, so a deadline still on its way is no cut, and ends and reaps the timer; a kill of the step's shell, on a cancelled run or at the end of the runner's sequence, ends the timer with it.
ci-leg.sh then writes `ordinary/status` as `8 cut: the leg's deadline, 60 s before the step's limit, and Bazel was interrupted`, or for a signal `8 cut: the step was signalled (SIGINT, then SIGTERM) at the step's limit or the run's cancel, and Bazel was interrupted` (a 130 or 143 is written only with `cut:` beside it), then `ordinary/wall-seconds`, and exits 1, so the step ends `failure` and the evidence, upload and verdict steps after it run, unless the run was cancelled.
An entry with no `step_minutes` of at least 2 fails the step by name, and `targets` refuses a step limit under 2 minutes.
A run whose shell is killed before it writes them (a lost runner, or a client still running 10 s after the runner's first signal) leaves neither `ordinary/status` nor `ordinary/wall-seconds`, and nothing needs them: `evidence` reads the BEP alone, keeps every event before a line the kill cut (`leg-evidence.test.sh`'s cut-BEP case), and with no BEP keeps nothing and exits 0; `verdict` judges the BEP, which a cut run leaves incomplete, so the leg fails, and reports the wall as unknown.
`ci-leg.test.sh` runs the step's `run:` text from ci.yaml as the runner does (`bash -e`): the deadline alone, with no signal from outside; the runner's signals; the deadline then the runner's signals, of which two are forwarded; a plain run that leaves no process behind; and a broken copy for each part (no deadline timer, no `exec`, Bazel in the foreground with no forward, a bare `wait` under `set -e`).
A client that takes longer than the 60 s margin to end leaves the step to its own limit. On a host leg the runner's signals arrive there, and ci-leg.sh forwards them. In the container they reach no process of the step, so the step ends at its limit with Bazel still running: the evidence and upload steps run and keep what Bazel wrote, and the verdict's `bazel run` then waits for the server until the job's limit cancels the leg. The leg ends `cancelled`, with the artifact its upload already kept. That path is not tested in the container; of the two interrupted runs measured, both clients ended about 0.1 s after their SIGINT (49882239289, 49879009811).
A leg cut by its job's own `timeout-minutes` is `cancelled`, so it runs no step under `!cancelled()`, keeps no artifact, and its result fails `ci-ok`.
With the test step's own limit below the job's, that takes ci-leg.sh's setup, or the steps after the test step, running past their measured bounds.
A test's `deadline:` tag gives its leg a limit of the deadline plus setup, 15 minutes of builds and `LEG_TAIL_MINUTES`, so the test step's own limit is at least the deadline and the builds, and a hung test is ended by its own Bazel deadline, a `TIMEOUT` in the BEP of a leg that still keeps its evidence.
The step's log holds what Bazel prints up to the cut; under `--test_output=errors` that is the output of tests that finished and failed, never of the test still running.

`verdict` reads `bazel-cache verdict --command test --requested <part> --action-logs <run>/action-stderr` as JSON, not its exit status alone: PASS, FAIL and INCOMPLETE all return status 0 from that reader.
The reader is the tree under test's `bazel-cache`, built in the leg's own Bazel server, so the common path costs one warm build. Where that build fails, because a member broke a package the reader depends on (`tools/bazelci/bep` or `tools/bazelci/execlog`), the leg builds the reader from the change base with `.github/scripts/base-tool.sh` and judges with it. Only that failure path pays for a second, cold Bazel server. Without it, such a leg would have no verdict, and so no failed-target file.
`evidence` keeps each failed action's stderr that the BEP names in `<run>/action-stderr`, since the verdict's own Bazel commands (the reader's `bazel build`, then its `bazel run`) are the next commands of the output base and empty `bazel-out/_tmp/actions`, where Bazel writes it; the verdict reads each failed build's log line from there.
Only a complete PASS for every requested label succeeds.
A FLAKY result or any failed attempt fails the leg.

## The evidence upload

The upload, under `!cancelled()`, keeps the whole `leg/` directory as `bazel-bep-<job>-<leg>`; on a cancelled run it skips, with the evidence and verdict steps.
A rerun replaces that leg's artifact with `overwrite: true`; legs not rerun keep their previous attempt's artifact, and so does a rerun leg that uploaded nothing.
If validation fails before a new leg directory exists, no new artifact is uploaded, but the failed job still fails ci-ok.

On test-arm64 and test-x86_64 a failed upload fails no leg (`continue-on-error: true`), and the step after it prints a warning that names the artifact and how its upload ended, so a missing artifact is never silent.
No job of the run reads these artifacts, and `verdict` reads the BEP on the runner, not the artifact.
Their readers come later.
Three say when one is missing, and one reads around it:
`merge-bot-check staging` prints `UNKNOWN: leg … has no bazel-bep-… artifact` and exits 3 (`packages/envoy/cmd/merge-bot-check/native_cache.go`).
`bazel/coverage-list.py --from-bep` and the test-times table writer (`tools/bazelci/cmd/test-times table`) refuse such a run as UNKNOWN, naming the leg, since a list or table without that leg would be partial;
`test-times supplement`, which folds later runs into the committed table, reads around the leg and prints one warning that names it, so that leg's tests keep their earlier rows.
In ci.yaml's runs of 2026-12-09 to 2026-12-16, a failed upload was a test leg's only failure once: after the leg's tests passed, GitHub's artifact service answered the upload's finalize call with an HTML page five times, so the leg waited 10.5 minutes before its verdict step printed PASS, and the job failed on the upload (job 153033541491).

The step's limit is 2 minutes.
Over 1,444 uploads of these two jobs in 112 passing runs of 2026-12-15, the longest took 6 s and 99 percent took 3 s or less.
The largest leg artifact measured is 58 MB, `bazel-bep-test-x86_64-7` of run 49672638092, which uploaded in 4 s; 2 minutes uploads it at 0.5 MB/s.

test-browser's upload still fails its leg: ci-ok's browser row accounting downloads every `bazel-bep-test-browser-<leg>` and fails without one (`.github/scripts/ci-ok-browser-rows.sh`), so a missing artifact there is a missing test record.
That step shares the other legs' `with:` (the `upload-with` anchor), not their step.

## The failed targets

On a merge group and on the merge bot's staging run, a leg whose verdict step failed runs one more step, `Keep the failed targets` (`.github/actions/failed-targets`).
It runs `ci-leg.sh failed-targets`, which runs `leg-failed-targets.sh` beside it: that asks `bazel query` for the source and BUILD files of `deps()` of each label the verdict did not pass, and of the tools `ci-executed.json` names, and hands them, the verdict and `ci-executed.json` to `merge-bot-check failed-targets`.
It builds `merge-bot-check` from the change base, `base.txt`'s commit, every time, through `.github/scripts/base-tool.sh`, never from the tree under test. `base-tool.sh` checks the base out in a worktree of its own, runs `bazel run` there under the frozen rc, and removes the worktree and its output base at its end. A group whose change breaks the compile of a package `merge-bot-check` depends on would otherwise leave no file exactly when its failed targets name the member that broke the build (staging run 51114548132, where `packages/envoy/internal/bus` did not compile).
The base is a commit of main that every leg of the run shares, so an argument the script adds works only once main's `merge-bot-check` takes it. A run outside Actions with no change base (`CI_COMPARISON_KIND=none`) builds the tool from the checkout.
The verdict (`bazel-cache verdict`) names each target's native status and the packages the command deleted, so the build events have one reader.
That writes the leg's failed-target file, in the format `packages/envoy/internal/dispatch/mergebot/cause.go` defines: each failed target with its status and every repository file it reads (each symlink those paths cross, every hop of its chain, and every file under a linked directory, by the paths git records), every file ci.yaml executes among them, the packages of the checkout, and the global files whose change reaches every target (Bazel's configuration, `.bzl` files, and the files `MODULE.bazel` and its extensions read by label).
The step uploads it alone as `bazel-failed-<check run id>`.
A file that cannot show every failed target and the files it reads says so (`complete: false`, with the reason), and no reader admits the leg on it.
A failed target whose files did not all read (its query missing, a path the checkout does not hold, the tools' query unreadable) is left out of the file: the bot removes a member that a failed target names alone, and what did not read could hold a second member's change.
So is a target the verdict does not show failing: a test that never ran (a run cut or crashed before it) or a pass whose evidence is incomplete names nothing a member broke, so the file leaves it out and is not complete, and the bot names no member from a target whose status is not a failed one (`FailedStatuses`).
Under `--keep_going` a failed build leaves every other target a result, so a run whose only failures are FAILED TO BUILD can give a complete file: each target that failed on its own action's error names the members whose change reaches it, and a build failure no member reaches is one the group did not cause.
Each target that failed to build carries the verdict's failure class (Bazel's failure detail category and code), log line (the first line of the failing action's stderr) and exit (the spawn's exit status), and whether its class is infrastructure: every class but the action's own error, `spawn.NON_ZERO_EXIT` (`ownFailureClasses` in `failed_targets.go`). That covers remote, cache, file-system, sandbox, worker, out-of-memory, timeout and lost-input failures, an internal error, and a class Bazel adds later. Exit codes cannot draw the line, because several of those failures still end a build with exit 1, such as a persistent worker that gives no response. Such a target, one whose spawn exit is 128 or more (a signal ended it), or one with no class or log line, names no member: the cause is unknown, and the bot splits the group rather than remove a member. A run whose Bazel exit is none of 0, 1 and 3 gives an incomplete verdict that names the exit (`infrastructure_exit`). The ordinary step reads the kernel's out-of-memory kill counts before and after the run, `/proc/vmstat` `oom_kill` (the whole runner's, so also the requires-docker containers outside the job's cgroup) and the job cgroup's `memory.events` `oom_kill`, into `leg/ordinary/oom-kills.json`, and logs both. Before the first reading it plants one kill, `tail /dev/zero` in a 32 MiB systemd scope. Where that kill ran, a count it does not raise by 1 reads as unread, null, never 0; where it cannot run, as in test-browser's job container, which has no systemd, the counts are used as read, and the file records `oom_control: not_run (exit N)` beside them. The scope lies outside the job cgroup, so on a hosted runner the machine's count is the one that decides. It also logs whether systemd-oomd or earlyoom runs, since their kills raise neither count. The kernel's kill of the compiler or linker that rules_go's builder runs makes the builder exit 1, as for a compile error, and only that count shows it. One rule (`legInfrastructure`) then marks the whole file `infrastructure`: such an exit; beside a target of the verdict that failed to build, a rise in either count or neither count read; or a target of the verdict whose build failure names no member. The counts mark no file whose failures are all failed tests, which R5 leaves to the members they reach. It reads every target of the verdict, before the writer leaves out a target whose inputs did not read whole and before the cut to the size limit, and the reader names no member from a marked file. The file records each count's rise as `oom_kills`, null where unread. ci-ok reads the same file, so in GitHub's merge queue an infrastructure failure that no member reaches fails ci-ok, and GitHub removes the group's pull request from the queue rather than merge it on a run that did not test it.
The format is version 2 (`FailedTargetsVersion`): the file is also not complete where a failed test can fail from a state no input shows, by a tag or attribute that runs it outside Bazel's sandbox (`no-sandbox`, `local`, `local = True`), lets it reach the network (`requires-network`), marks its result as one its inputs do not decide (`external`), or names a shared server on an older head (`job-service=<service>`). `service_test_tags` keeps `external` on a service owner whose sandbox exits it removes, since its tests still read the checkout and the host's tools. `leg-failed-targets.sh` reads those from one more query, of the failed targets' own rules. Such a target stays in the file, so a member whose change reaches it still leaves. The bot reads a version-1 file as incomplete.
The file is compact JSON within the bot's 32 MiB (`FailedTargetsLimit`); past it the writer keeps the failed targets whose entries are smallest that fit and marks the file not complete, so the bot still reads it, and lands no group on it, instead of retrying a read error. A target it keeps still names a member whose change reaches it alone.

ci-ok reads these files to tell a failure the group did not cause from one it did ([a failure the group did not cause](ci-job-targets.md#a-failure-the-group-did-not-cause)); the merge bot reads the same artifact. Only a merge group lands on that pass: the bot still splits a staging group whose run concluded failure.
The leg stays failed either way: the step changes no verdict.
A pull request's run, a train, a dispatch other than the merge bot's staging run, and a leg whose verdict passed skip the step.

## Memory: what Bazel reserves for the largest actions

Bazel starts a local action once the CPU and memory it reserves fit in what is left (or when nothing else runs), and reserves 100 MB for a test that names no size and 250 MB for another action.
A hosted runner has 16 GB and 4 CPUs, so Bazel ran four actions at once whatever their memory, and in run 49231659819 three legs lost their runner after swapping: the machine lines showed available memory falling to 1.1 GB with two Go compiles of 6.2 and 5.1 GB resident.
So each action that holds much more than its default reserves what it was measured to use, and the leg's budget is what the runner leaves for actions, less what the reservations still miss.

- A Go package's compile reserves memory by its number of source files, from 1.3 GB at 150 files to 7 GB from 1,140, and a link by its number of inputs, 5 GB from 2,500 (`patches/rules_go-action-memory.patch`, which gives the measurements).
  The dispatch API package's compiles (1,876 and 1,904 files at 24995b3d) peaked at 5.4 and 6.3 GB with 4 CPUs, so two of them still never run at once.
  It and the leg's other reservations share the budget below, 9,600 MB, so it runs beside up to 2,600 MB of them; a reservation above the budget runs only when nothing else does, and at 8.5 GB of an 8,000 MB budget its race compile waited 20 minutes behind one other test in run 50601219288's `test-arm64 (11)`.
  A package of a generated Pulumi SDK reserves 52 MB a file, from 1.3 GB to 8.5 GB from 124 files, since its few files of generated types peak higher: gcp `compute` (287 files) at 7.4 GB and aws `ec2` (183) at 3.4 GB here, which ran at once in run 49315318350's `test-arm64 (3)` (6.6 GB and 5.0 GB at its last machine line) until the runner was lost.
- Each test that is not `exclusive-if-local` and that held 1,000 MB or more at once in the test legs of group runs 50592398535 and 50601219288 reserves its peak and a tenth more in a `resources:memory:<MB>` tag, whose comment names where that peak was read: the run, the leg and the machine line, or, for a test measured again by sampling its process tree, the architecture, the pause between readings and the peak summed RSS, or the peak summed PSS where the tree's processes share most of their pages (the dispatch command's merge-bot runtime test: 2,595 MB by summed PSS, 15.1 GB by summed RSS).
  A machine line lists the three largest processes every 15 s, so each figure is a lower bound.
  `//packages/envoy/internal/dispatch/api:api_test` runs as eight shards; one shard held 7,756 MB and its Postgres 476 MB (#10241's run 50191670816), so each shard reserves 9,600 MB, the whole budget, and runs only while nothing else runs.
  The API test parts that take a Postgres reserve 2,500 MB (`_API_PART_TAGS`): the largest of their binaries held 1,282 MB and its Postgres 382 MB in that run, and the tag keeps half again over the sum, since a machine line gives a lower bound.
  `//packages/envoy/cmd/listener:listener_writer_inventory_test` reserves 3,900 MiB from another measure: its test binary, the five copies of it that it starts and their `go list` compiles raised a 4-CPU build pod's used memory, page cache included, by at most 3,524 MiB in three runs.
- Builds that hold gigabytes reserve them too: the dashboard's Vite build (`//packages/dispatch:web_dist`, 5,600 MB), the historical web build (`:legacy_web_dist`, 5,200 MB) and the declarations' tsc (`:typecheck_declarations`, 2,300 MB), through `bun_build`'s `memory` and `dispatch_web_build`'s `resource_set`.
- The darwin vets of the envoy and daemon modules, whose `go vet` compiles several of their packages at once, run alone (`exclusive-if-local`), as the infra module's already did.
- A test that runs the host go compiles inside the one slot its own test holds, so Bazel's accounting does not see those compiles: in run 49293949881 two of them reached 7.2 and 4.6 GB and the leg swapped until it lost its runner.
  Each such test that is not `exclusive-if-local` reserves what its host go held, with `cpu:2`: `//packages/envoy:go_vet_linux` (6.4 GB), the envoy module's three cipher vets and its modellive vet, the dispatch command's two-build tests, `//packages/envoy/infra/host:host_pulumilive_test`, `//packages/daemon/cmd/legion:legion_test` and `//.github/scripts:check_test_sleeps` (7.4 GB in one compile of its golangci-lint: untagged, it ran beside `go_vet_linux` in run 51197596762's `test-arm64 (8)` until the runner ran out of memory).
  The dispatch command's checkout-build test runs no go command: the `:checkout_builds` action (`packages/envoy/cmd/dispatch/checkout_builds.bzl`) makes its builds and reserves, in its `resource_set`, the 5,216 MB they held in run 50601219288's `test-arm64 (3)` and a tenth more, with two CPUs.
  The dispatch command's merge-bot runtime test runs no go command either, except in a planted control: it takes its servers from that action and its worker and checker from their `go_binary` rules, and reserves what its concurrent cases held.
  The legs also restore the go-envoy-race cache for the host-go forced-order tests, so their race builds are not compiled from nothing.
  `//packages/envoy/scripts:forced_order_linked_test` runs the declared go with an empty build cache, so it compiles its race build, the dispatch API package among it, in its own action, and reserves what its process tree held, read once a second in a 4-CPU arm64 build Job, and a tenth more, with `cpu:2` (3,300 MB).
  `cpu:2` counts each as two of the leg's four CPUs, although its go can run more compiles at once: Bazel admits a `cpu:4` request beside at most one running action.
- bazel-remote, the job's remote cache server (`.github/actions/setup-bazel/remote-cache.sh`), runs outside Bazel's accounting as well. It keeps buffers for each blob read in flight (a read buffer of up to 2 MiB, gRPC's send buffer and a zstd decoder), and Bazel asks for every input a local action lacks at once, with up to 10,000 calls in flight by default. On 2026-12-17 five legs swapped and lost their runner after bazel-remote peaked at 7.1 to 10.0 GiB, with the swap full and under 1.8 GiB available at their last machine line (runs 49992365042, 49992367099, 50059635922, 50061574830 and 50078260347); the Bazel server (1.4 to 2.2 GiB), host-go compiles (up to 2.5 GiB) and links (up to 3.6 GiB) ran beside it. The start lets each Bazel command hold at most 100 calls to the cache at once (`--remote_max_connections=1` and `--remote_max_concurrency_per_connection=100`, [How many actions Bazel runs at once](ci-caches.md#how-many-actions-bazel-runs-at-once)).
- `.bazelrc#build:ci --local_resources=memory=9600` is the budget: over the 54 test legs of those runs, the runner left at least 11,690 MB for actions (MemAvailable at a leg's first machine line, plus the processes then listed, less the largest Bazel server, bazel-remote and runner seen later), and the reservations above still missed at most 2,060 MB at once.
  A tagged test runs beside others while their reservations fit the budget, the packing counts the share of the runner it reserves, and it keeps two tests whose reservations exceed the budget together on different legs, reading the budget from this line ([graph selection and partitioning](ci-job-targets.md#graph-selection-and-partitioning)).

Each ordinary run logs a machine line every 15 s, with each large process's Bazel test (`TEST_TARGET`, read from it or its nearest ancestor) and, for a Go compiler, its package, so the next run that comes near the runner's memory names what held it.

## The attempt-order targets

The attempt-order model's order targets run, for each host (Claude Code, Codex and Oh My Pi), the model's transition cover, full orders that together take every transition of each variant's reference graph (`packages/pi-shared/test/attempt-orders.ts#transitionCover`), and a fixed number of random full orders of a seed (`packages/pi-shared/test/attempt-orders.ts#randomOrders`).
Each target runs one host driver: Claude Code and Codex each use one named test for the target's shard, while Oh My Pi runs each order as a separate test so its harness resets state between orders.
The tests are those of packages/claude-envoy/tests/attempt-orders-claude-transitions.ts, packages/claude-envoy/tests/attempt-orders-codex-transitions.ts and packages/pi-envoy/test/attempt-orders-pi-transitions.ts, which their packages' scripts `test:orders:claude`, `test:orders:codex` and `test:orders:pi` run.
No name of theirs is a test file's, so no package's `bun run test` runs them.
Every `/order` cell stays covered by each host's cell cover, the fast test, which the plugins' own Bun targets run on every change that reaches them.

They are Bazel test targets with no class tag, so the graph selects them as it selects any arm64 test ([graph selection](ci-job-targets.md#graph-selection-and-partitioning)): on a pull request whose change reaches their inputs, and on every merge group, scheduled run and dispatch naming test-arm64, where Bazel's test cache answers each target whose inputs did not change.
They carry neither `slow`, since none measures above 600 s, nor `merge-group-placement`, so a pull request that changes their inputs runs them.
Claude Code's six order targets (`//packages/claude-envoy:bun_test_orders_claude_<index>`), Codex's one (`//packages/claude-envoy:bun_test_orders_codex_0`) and the three model targets (`//packages/pi-shared:bun_test_models_<host>`) are `moderate` tests, which `.bazelrc#test:ci --test_timeout=60,300,900,4200` bounds at 300 s, about three times the slowest of them (103.3 s in CI at 52a85448), so Bazel names a hung target well inside its leg's limit.
The scripts keep their 480 s guards for a run outside Bazel, and in CI the 300 s bound fires first.
Oh My Pi's four order targets (`//packages/pi-envoy:bun_test_orders_pi_<index>`) are `long` tests, which that flag bounds at 900 s, so the launcher of `test:orders:pi` ends each target's run 480 s after its start.
Each order target's `env` passes its shard (`ATTEMPT_ORDERS_SHARD`), the fixed seed 2471 (`ATTEMPT_ORDERS_SEED`) and its host's digest file (`ATTEMPT_ORDERS_DIGEST_FILE`); no flag of a leg passes any of them.
These targets need no install of Oh My Pi, Claude Code or Codex, since the drivers stand in for each host process.

On a run that changes a host's order targets' inputs, the host's targets together run one eighth of the host's transition cover and the seeded orders of two seeds: 2471 and a second seed.
The eighth and the second seed come from the SHA-256 digest of the targets' own Bazel inputs, which a genrule beside them writes over their srcs and data and the Bun macro's pins, install inputs and runner (`packages/claude-envoy/BUILD.bazel#attempt_orders_digest`, which Claude Code's and Codex's targets share, since they name the same inputs, and `packages/pi-envoy/BUILD.bazel#attempt_orders_pi_digest`), so a test result is a pure function of its inputs and Bazel's cache holds.
The eighth is the digest's first 8 hex digits as an integer modulo 8, and the second seed its next 8 hex digits as an unsigned 32-bit integer (`packages/pi-shared/test/attempt-order-shards.ts#orderDraw`).
The model targets run whole on each run that changes their inputs.
The other seven eighths of a cover run on later changes to its targets' inputs.
The digest picks the eighth, not a turn, so seeing all eight takes about 22 input changes on average: 8 × H(8) ≈ 21.7, where H(8) is the eighth harmonic number.
No scheduled run draws a new seed: it selects the targets whole, and the test cache answers each one whose inputs, and so whose digest, did not change.

The model's own per-variant checks run in `packages/pi-shared/test/attempt-orders-models.ts`, also outside Bun's discovery.
The required `ATTEMPT_ORDERS_MODEL_HOST` selects `claude`, `codex` or `pi`; a missing or invalid value refuses to load the file and names that variable.
Each host's `//packages/pi-shared:bun_test_models_<host>` target sets it and runs pi-shared's one `test:models` script.
The model targets check every variant's bounded paths, disjoint outcomes, transition and cell covers, seeded orders and selected-order legality.
One more row per host checks that its cell covers witness every `/order` cell that lists it.
The source and recovery cells' witness-title check and the other light rows stay in `packages/pi-shared/test/attempt-orders.test.ts`, in pi-shared's `test:main` lane.
`test:models` sets a 480000 ms row guard and loads the row-deadline preload; the guard ends a hung row when the script runs on its own.
In CI each model target's 300 s bound starts before Bun does, so it ends a hung row first.

Oh My Pi's script runs `packages/pi-envoy/test/attempt-orders-pi-batches.ts`, which runs the shard's orders in batches of at most 300, one after another, each a `bun test` process of its own.
Each simulated process of an order loads the extension afresh, and Bun keeps every module a process loads until that process ends, so one process of a whole shard grew about 3 MiB an order (1,448 MiB at 304 orders in a pod); a batch process's peak is one batch's, however many orders its shard holds.
Each batch adds a Bun start: in a pod a batch of 300 spent about 2 s outside its rows (shard 0/8 of seed 2471: 9 batches, 117.5 s, of which the rows took 98.8 s).
Each batch registers only its own orders, each a row of its own under the same 60 s guard and row-deadline preload.
The launcher reads the fixed seed, the eighth and the second seed once, builds the shard's plan once and hands each batch its orders.
It writes the one JUnit report Bazel asks for, holding every batch's rows, and the run fails when a batch fails, ends without a report, or reports other rows than its orders or a skipped row; the later batches still run.
It ends the run 480 s after its start, stopping the batch that runs, and fails, naming the shard, the eighth, both seeds, the line that runs the shard again and how many orders ran.

The launcher holds the whole shard's plan while each batch runs, so a shard's peak is that plan beside one batch.
After its batches it prints one `pi-shard-memory` line, a JSON object (`packages/pi-envoy/test/attempt-orders-pi-batches.ts#ShardMemory`).
On Linux its `sampled_peak_tree_rss_bytes` is that peak as sampled: the largest sum of VmRSS over the launcher and every live process below it, each found by the PPid of its `/proc/<pid>/status`, in samples the launcher takes every 50 ms (`sample_interval_ms`) while it awaits a batch; `samples` counts them and `sampling_window_ms` is the time they span.
A page two of those processes share counts once for each.
The sum holds the launcher and its descendants only: the processes above the launcher, `bun run` and `bazel/bun/runner.sh` among them, and the leg's other processes are not in it.
No sample falls while the launcher builds the plan or reads a batch's report, since its timer fires only while its event loop is idle: `launcher_vmhwm_after_plan_bytes`, the kernel's high-water mark of the launcher's own RSS once the plan is built, holds the planning peak, and `launcher_vmhwm_bytes` the launcher's own peak over the run.
`child_max_rss_bytes` is the largest maxRSS that Bun reports in the resource usage of a batch process once it has exited.
It is the runtime's figure, not one the launcher measures for a batch alone, and it shows nothing of the tree's sum.
A value no read gave is null, `unavailable` says why the peak has none (a host without `/proc`, or no sample that could read the launcher), `metric_errors` holds the first failed read of each kind, and none of it changes a batch's verdict.
A CI run of a `bun_test_orders_pi_<index>` target gives a CI shard's figure: that line in the target's test.log, in the `bazel-bep-test-arm64-<leg>` artifact of the leg that ran it.

Each Bazel order target runs one shard of its host's eighth and seeds.
The partition is fixed and part of the tests (`packages/pi-shared/test/attempt-order-shards.ts#shardPlan`): eighth `<e>` holds each cover order whose index in the cover leaves `<e>` when divided by 8, and the target's `ATTEMPT_ORDERS_SHARD`, `<index>/<count>`, holds each order of that eighth whose position in it leaves `<index>` when divided by `<count>`, and each seeded order of either seed whose index leaves `<index>`.
So a host's targets hold each order of the eighth and of both seeds once, and the eight eighths together hold the whole cover.
A file started without a shard, or without a readable digest file or the variables that override it, does not load, and its error names the variables.
A failure names its selection, its index in the whole selection with the call that rebuilds the order (`packages/pi-shared/test/attempt-orders.ts#formatSelectedOrder`), and for a cover order its eighth.
Each target prints the line that runs its shard's orders again, in its host's package directory; `packages/claude-envoy/README.md`'s "The attempt orders" gives it for each host, and the commands that run each whole cover outside CI.

Each host's count of order targets is the denominator of its shards (`packages/claude-envoy/BUILD.bazel#_ORDER_SHARDS` and `packages/pi-envoy/BUILD.bazel#_ORDER_SHARDS`): 6 for Claude Code, 1 for Codex and 4 for Oh My Pi.
Each count aims to keep its host's slowest target at three quarters of its bound or less in CI: 225 s of the 300 s bound for Claude Code and Codex, and 360 s of the launcher's 480 s for Oh My Pi.
A leg's limit follows its selection ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), so no job's limit bounds the counts.
A host whose slowest target takes more than its three quarters in CI gets one more target, and the first CI run at the new count checks it again.
A projection from a measurement outside CI that puts a host's slowest target above its three quarters raises its count as well, before the change reaches CI, to a count whose projection does not.

Measured in a build Job of 4 CPUs and 8 GiB at 5f30610a, every target run 4 at a time over its whole cover and the fixed seed's seeded orders, at the counts that tree had: Claude Code's 44 shards took 213 to 341 s each, 12,015 CPU-s in all; Codex's 8 shards 73 to 82 s, 620 CPU-s; Oh My Pi's 9 shards 1,130 to 1,269 s, 11,072 CPU-s; and the model targets 388 s (Claude Code), 102 s (Oh My Pi) and 27 s (Codex); 24,224 CPU-s in all, in 6,763 s of wall time.
Seed 2471's seeded orders alone, at 00d12a40, took Claude Code 122 s (5,200 orders), Codex 16 s (510) and Oh My Pi about 140 s (1,400), about 278 s in all.
The transition covers hold 300,241 orders for Claude Code, 18,157 for Codex and 72,261 for Oh My Pi.
A run that changes every host's inputs runs an eighth of each cover, both seeds' orders and the models: about 2,930 CPU-s (the whole-cover figures less the fixed seed's orders, over 8), 556 and 517, so about 4,000 CPU-s in that Job, an estimate of 40 to 52 CPU-min in CI, where claude-envoy's test rows ran 1.3 to 1.7 times faster than in such a Job.
By host, an eighth and both seeds' orders over the host's count come to about 290 s a target for Claude Code, 110 s for Codex and 410 s for Oh My Pi in that Job, about 170 to 220 s, 60 to 85 s and 240 to 320 s in CI: averages over each host's targets, and projections.
The CI readings below come from runs in which a pi-shared job ran Claude Code's and Codex's order targets and the models, and a tooling-checks job ran Oh My Pi's.
In CI run 48941795965 at 193bf73e the targets took 129.8 to 151.3 s for Claude Code, 115.6 s for Codex and 142.7 to 234.2 s for Oh My Pi, and the models 155.1 s (Claude Code), 39.7 s (Oh My Pi) and 11.4 s (Codex), each under its host's three quarters of its bound.
In CI run 48983710125 at 52a85448 the targets took 60.6 to 72.6 s for Claude Code, 47.8 s for Codex and 170.1, 162.7, 159.8 and 166.9 s for Oh My Pi, and the models 103.3 s (Claude Code), 25.9 s (Oh My Pi) and 6.9 s (Codex).
`.github/ci/test-times.json` holds no row of these targets yet, so the selector packs each at its job's estimate and names it in a notice until a table written from a run of the legs holds them.

Each variant's count of seeded orders is fixed (each test file's `RANDOM_ORDERS`), 5,200, 510 and 1,400 for each seed for the three hosts.
The counts were 8% of each variant's cover at cb323824, rounded down to hundreds for Claude Code and Oh My Pi and to tens for Codex, when the covers held 66,727 orders for Claude Code (13,923, 24,858, 13,973 and 13,973 for plain/bridge, plain/mod-prompt, command/bridge and command/mod-prompt), 6,535 for Codex (5,684 plain and 851 command) and 18,218 for Oh My Pi (11,965 plain and 6,253 command).
A seeded order is a full one; there it was on average 1.00 to 1.13 times as long as its variant's cover orders, so the seeded orders added 7.6% to 8.6% of each variant's cover steps (a count, in an agent pod on 2026-12-08, of each variant's cover and seed 2471's orders and their mean lengths at cb323824).
Those are the model's steps, not time, and they show nothing of the bound, which is on time: one seed's orders may add a tenth of the whole cover's time.
So each target prints, for each variant, how many of its transition-cover orders and of its seeded orders passed and the milliseconds each took (`Completed ... orders for <host>/<kind>/<mode>: <n> transition-cover orders in <ms> ms, <n> seeded orders in <ms> ms`).
In CI run 48235630830 at 1aa3c1a3, on the smaller covers of that time (each target's test.log), the seeded orders took, as a share of the cover's time, 5.5%, 6.1%, 6.0% and 7.7% for Claude Code's plain/bridge, plain/mod-prompt, command/bridge and command/mod-prompt, 8.2% and 5.4% for Codex's plain and command, and 7.2% and 7.6% for Oh My Pi's plain and command: every variant is under the tenth.
In Kubernetes Jobs at seed 2471, on covers of 303,921 Claude Code, 23,245 Codex and 72,261 Oh My Pi orders, they took 1.44% to 2.18%.
Oh My Pi's launcher prints those lines for the whole shard, from the times its batches' reports give their rows, and then the batches' total time beside their rows' time.
Claude Code's and Codex's scripts retain their 8-minute single named-test guard; Oh My Pi's script retains each order's 60 s row guard (the comment on test:orders:pi in packages/pi-envoy/package.json).

## The daily pair: the cacheable tests again from nothing

On a run that owes the daily pair (the scheduled run of main, or a dispatch with `daily-comparison`), each leg runs `daily` after its ordinary run: its daily set (its tests not tagged `external` and not withheld) again from nothing, in an output base of their own with no cache, as [The daily run with no cache](ci-caches.md#the-daily-run-with-no-cache) says.
Before starting it, the leg verifies that runtime.bazelrc still has the SHA-256 frozen by `service`.
It compares the ordinary and the fresh BEPs with `bazel-cache daily` once.
A leg whose daily set is empty writes `leg/daily/empty` and invokes neither the fresh run nor the comparator.
When a daily pair is owed, the leg requires a complete PASS from both BEPs, a run from nothing no cache served (`leg/fresh/cache-hits.txt` empty) and comparator status 0.
The artifact holds `ordinary/`, `fresh/` and `daily/` together so the comparison can be read from the actual executions, and the `daily-report` job reads every leg's.
