# Notes for test-arm64 and the shared test-leg steps

The `test-arm64` legs, as many as the selection needs and at most 12 ([legs from the selection](ci-job-targets.md#legs-from-the-selection)), run the untagged machine class selected by `targets`.
The x86_64 and browser jobs reuse the same step bodies through YAML anchors and `.github/scripts/ci-leg.sh`.
Their class-specific preparation is documented in [test-x86_64](ci-job-test-x86_64.md) and [test-browser](ci-job-test-browser.md).

## Manifest validation and preparation

`validate` checks `selection.json`, the leg's part and `base.txt` before running a test.
A missing, malformed or incomplete manifest, wrong run or head, future attempt, a leg number the manifest does not hold, or a differing part fails by name.
An earlier attempt of the same run and head is allowed: GitHub's rerun-failed-jobs can rerun a leg without rerunning `targets`.
A validated empty part runs no tests and passes; the result reader itself refuses an empty requested set.

`restores`, the first step after the selection's download, validates the manifest and writes step outputs of the leg's own job: `empty=true` for an empty part, on which every restore, install and setup step skips, so an empty leg runs only `ci-leg.sh`'s steps, its checkout, its download and its upload; `go-envoy-infra`, on which the infra restore runs only for a part that holds one of that entry's two host-go readers, `//packages/envoy/infra:go_vet_darwin` or `//packages/envoy/infra/host:host_pulumilive_test` ([the family](ci-caches.md#the-go-envoy-infra-fill-and-the-hash-in-its-key)); and `go-envoy-darwin-vet`, on which a test-x86_64 leg restores the envoy module's darwin vet's own build cache only for a part that holds `//packages/envoy:go_vet_darwin` ([the family](ci-caches.md#what-the-go-envoy-darwin-vet-fill-builds)).
`prepare` installs only what the selected tests need: user-namespace permission, checkout dependencies, tool modules and additional Postgres services; in the x86_64 image leg it builds the listener image for its readers ([the listener image](ci-job-test-x86_64.md#the-listener-image)).
No step condition reads a part file; every other preparation decision stays inside the script.
The arm64 legs restore go-daemon, then go-envoy-test, and the elan home before tests can write them.
All legs use setup-bazel's shared repository cache and R2 remote cache, with no Bazel disk cache or disk-cache fill.
The actual repository-cache and remote-cache behavior is described in [the cache notes](ci-caches.md#the-bazel-caches).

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
`LEGION_RUN_FUZZ_ITERS` and `LEGION_KEPT_PROPERTY_RUNS` come from the test steps' event-derived environment, never this rc.
The service step makes the file read-only and records its SHA-256 in `leg/runtime.bazelrc.sha256`.
`ordinary` refuses a runtime.bazelrc whose SHA-256 is not the one `service` recorded, and runs with that frozen configuration.

## Execution, evidence and verdict

`ordinary` runs `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over the exact part.
A dispatch with `fresh: true` adds `--nocache_test_results` without changing selection.
The script records Bazel's exit status and continues so evidence can be kept and the verdict can judge the BEP.

`evidence`, under `always()`, copies each result's test.log, test.xml and test.outputs beside `ordinary/bep.json`, into the directory the leg uploads, since bazel-testlogs is outside it.
It writes test-results.jsonl with executed, locally reused or remotely reused provenance.
Each executed result of a Go test becomes test2json events under `ordinary/go-test-events/`, the layout `tools/bazelci/cmd/ci-test-results` reads.
Before Bazel starts, `ordinary` writes that directory's pre-execution ledger: `bazel/invocations.jsonl`, which names the one invocation `<job>-<leg>`, and in `bazel/<job>-<leg>/` the requested labels as `targets.txt` and an empty `executed.jsonl`, so a missing or cut BEP never reads as a run that held nothing.
`evidence` adds a copy of the BEP as `bep.json`, each executed result's events file to `executed.jsonl`, and `go-targets.txt`, the Go results the BEP configured, executed or reused.
A Go result is a `go_test`'s, or a wrapper's whose data holds its ci-inner `go_test`, as a Go `service_test`'s does; a shell `service_test` is not one.
A leg that runs no `bazel test` writes no ledger.

`verdict` reads `bazel-cache verdict --command test --requested <part>` as JSON, not its exit status alone: PASS, FAIL and INCOMPLETE all return status 0 from that reader.
Only a complete PASS for every requested label succeeds.
A FLAKY result or any failed attempt fails the leg.

## The evidence upload

The upload, also under `always()`, keeps the whole `leg/` directory as `bazel-bep-<job>-<leg>`.
A rerun replaces that leg's artifact with `overwrite: true`; legs not rerun keep their previous attempt's artifact.
If validation fails before a new leg directory exists, no new artifact is uploaded, but the failed job still fails ci-ok.

On test-arm64 and test-x86_64 a failed upload fails no leg (`continue-on-error: true`), and the step after it prints a warning that names the artifact and how its upload ended, so a missing artifact is never silent.
No job of the run reads these artifacts, and `verdict` reads the BEP on the runner, not the artifact.
Their readers come later. One says when one is missing:
`merge-bot-check staging` prints `UNKNOWN: leg … has no bazel-bep-… artifact` and exits 3 (`packages/envoy/cmd/merge-bot-check/native_cache.go`).
Two read around a missing leg and pass, so the run's warning is what names it:
`bazel/coverage-list.py --from-bep` lists the tests of each leg artifact it finds and fails only when it finds none, so the missing leg's tests are left off the list;
the test-times table writer (`tools/bazelci/cmd/test-times`) reads every `bep.json` under a run and fails only when there is none, so a leg whose artifact is missing gives its tests no sample from that run.
In ci.yaml's runs of 2026-12-09 to 2026-12-16, a failed upload was a test leg's only failure once: after the leg's tests passed, GitHub's artifact service answered the upload's finalize call with an HTML page five times, so the leg waited 10.5 minutes before its verdict step printed PASS, and the job failed on the upload (job 153033541491).

The step's limit is 2 minutes.
Over 1,444 uploads of these two jobs in 112 passing runs of 2026-12-15, the longest took 6 s and 99 percent took 3 s or less.
The largest leg artifact measured is 58 MB, `bazel-bep-test-x86_64-7` of run 49672638092, which uploaded in 4 s; 2 minutes uploads it at 0.5 MB/s.

test-browser's upload still fails its leg: ci-ok's browser row accounting downloads every `bazel-bep-test-browser-<leg>` and fails without one (`.github/scripts/ci-ok-browser-rows.sh`), so a missing artifact there is a missing test record.
That step shares the other legs' `with:` (the `upload-with` anchor), not their step.

## The merge bot's failed targets

The merge bot splits a red group in halves unless it can name the cause: the member whose change reaches a failed test leaves, and a failure no member reaches lands.
Each failed target's label, status and every repository file it reads is that evidence, in the format of `FailedTargetsFile` in `packages/envoy/cievidence`, which the writer and the bot's reader both use.
The BEP holds the labels, the statuses and whether every requested target ran to a result, but not the files a target reads, so a step of the leg writes them while the checkout and the run's Bazel server are still there.

`attribute` (`.github/scripts/leg-attribute.sh`), after the leg's evidence upload and before the verdict, runs only on the `group` route (a merge group, the train and the merge bot's runs) and only where the ordinary run exited other than 0 or a test summary is not `PASSED`.
It runs `bazel run //tools/bazelci/cmd/failed-targets`, which reads `leg/ordinary/bep.json` and `leg/ordinary/status`, queries `deps()` of the failed targets with the leg's startup options, adds what CI executes outside the graph (`repositoryinputs.ExecutedByCI`) and each workspace file a repository rule or a patch of MODULE.bazel reads (`//bazel:repository_inputs`, which `//bazel:repository_inputs_test` holds to MODULE.bazel), and writes `$RUNNER_TEMP/merge-bot/failed-targets.json`.
A Starlark (`.bzl`) file is no global file there: each failed target's inputs hold the BUILD and Starlark files its own packages load, from `bazel query 'buildfiles(deps(<target>))'`, and the Starlark files MODULE.bazel loads, which every target reads. So an edit to one package's macros reaches that package's failed tests and not the rest of a red group.
The writer asks for each target's loads alone for 5 minutes (`--load-budget`), then for the targets left in one query, which gives each of them the union: never fewer files than its own.
The budget is checked between queries, so one slow query can still run past it; the step's 10-minute limit then stops the writer, and the leg uploads no file.
In run 49673117369 the step took 16 to 30 seconds.
The file says `complete: false`, with the reason, where any of that could not be read; the bot then never lands the group on it.
It also says `complete: false` where a failed test can fail from a state no input shows: a tag or attribute that runs it outside Bazel's sandbox (`no-sandbox`, `local`, `local = True`), lets it reach the network (`requires-network`), or gives it a server the job's tests share (`job-service=<service>`, `bazel/go/services.bzl`). The target stays in the file, so a member whose change reaches it still leaves.
The format is version 2 (`FailedTargetsVersion` in `packages/envoy/cievidence`); the bot reads a version-1 file, whose `complete` held none of these limits, as incomplete.
A failed target whose files did not read whole is left out of the file: the bot removes a member that a failed target names alone, and a file that does not read could hold the change of a second member that reaches it.
The bot reads no file past 32 MiB (`FailedTargetsLimit` in `packages/envoy/cievidence`), and holds a larger one as a read error it retries.
In run 49673117369 of 2026-12-15 each failed leg's file held one failed target and was 32 KB to 2.5 MB: the largest, a target of 35,462 inputs, was 2,553,616 bytes and its artifact 330,340, so a leg of about 13 such failures would pass the bound.
Past it the writer keeps whole the failed targets whose entries are smallest that fit (`--limit`), and the file says `complete: false`; where not one fits it writes no file.
The next step uploads the file, alone, as `bazel-failed-<job.check_run_id>`, the name the bot looks for: a check run id is new on each attempt, so a re-run of the leg leaves attempt 1's file beside its own.

A leg that failed before its tests left no BEP and uploads no file, so the bot reads it by its failed step: a setup step's failure restarts the run.
Both steps carry `continue-on-error`, and `attribute` exits 0 whatever happens, so a fault of the writer reads as a missing file, an unexplained failure that splits the group, and never changes the leg's verdict.
The file holds no `failed_input_keys`: only the bot's identical-input retry reads them, against a record of `main` that no workflow publishes yet, so a flaky target counts as a failed one, with no retry: the member whose change reaches it leaves, and one no member reaches lands with the group.

A failed native envoy-go leg (`ci-job-envoy-go.yaml` and `ci-job-envoy-go-race-docs.yaml`) writes no file, so the bot reads its failure as unexplained and the group splits.
Those legs run `go test` outside Bazel against one Postgres and one NATS that all their packages share, so a change in one package can fail another package's test through state no input list shows: their evidence could never be complete, and the bot could never land a group on it.
They were also rarely the failing leg: in the 55 failed merge-group runs of 2026-12-10 to 2026-12-17, 1 of the 121 failed test jobs of the jobs ci.yaml still runs was a native leg (72 test-arm64, 42 test-x86_64, 6 test-browser).
Giving each native test its own database, as the port of those packages to Bazel targets does, ends this.

## Memory: what Bazel reserves for the largest actions

Bazel starts a local action once the CPU and memory it reserves fit in what is left, and reserves 250 MB for an action that names nothing.
A hosted runner has 16 GB and 4 CPUs, so Bazel ran four actions at once whatever their memory, and in run 49231659819 three legs lost their runner after swapping: the machine lines showed available memory falling to 1.1 GB with two Go compiles of 6.2 and 5.1 GB resident.
The largest actions now reserve what they were measured to use:

- A Go package's compile reserves memory by its number of source files, from 1.3 GB at 150 files to 8.5 GB from 1,140, and a link by its number of inputs, 5 GB from 2,500 (`patches/rules_go-action-memory.patch`, which gives the measurements).
  The dispatch API package has 1,730 files and its compile peaked at 7.4 GB here and 8.1 GB in CI, so two of its compiles no longer run at once.
  A package of a generated Pulumi SDK reserves 52 MB a file, from 1.3 GB to 8.5 GB from 124 files, since its few files of generated types peak higher: gcp `compute` (287 files) at 7.4 GB and aws `ec2` (183) at 3.4 GB here, which ran at once in run 49315318350's `test-arm64 (3)` (6.6 GB and 5.0 GB at its last machine line) until the runner was lost.
- The tests whose own binaries were measured largest reserve it with a `resources:memory:<MB>` tag: `//packages/envoy/internal/dispatch/api:api_test` (7.1 GB) and `//packages/envoy/cmd/listener:listener_test` (4.7 GB).
- The darwin vets of the envoy and daemon modules, whose `go vet` compiles several of their packages at once, run alone (`exclusive`), as the infra module's already did.
- A test that runs the host go compiles inside the one slot its own test holds, so Bazel's accounting does not see those compiles: in run 49293949881 two of them reached 7.2 and 4.6 GB and the leg swapped until it lost its runner. `.bazelrc#build:ci --local_resources=memory=8000` leaves half the runner's memory for them, and an action whose own reservation is larger still runs, alone. The legs also restore the go-envoy-race cache, so the race builds the forced-order tests make are not compiled from nothing.

Each ordinary run logs a machine line every 15 s, with each large process's Bazel test (`TEST_TARGET`, read from it or its nearest ancestor) and, for a Go compiler, its package, so the next run that comes near the runner's memory names what held it.
