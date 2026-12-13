# Notes for test-arm64 and the shared test-leg steps

The three `test-arm64` legs run the untagged machine class selected by `targets`.
The x86_64 and browser jobs reuse the same step bodies through YAML anchors and `.github/scripts/ci-leg.sh`.
Their class-specific preparation is documented in [test-x86_64](ci-job-test-x86_64.md) and [test-browser](ci-job-test-browser.md).

## Manifest validation and preparation

`validate` checks `selection.json`, the leg's part and `base.txt` before running a test.
A missing, malformed or incomplete manifest, wrong run or head, future attempt, absent leg or differing part fails by name.
An earlier attempt of the same run and head is allowed: GitHub's rerun-failed-jobs can rerun a leg without rerunning `targets`.
A validated empty part runs no tests and passes; the result reader itself refuses an empty requested set.
Once the selection is accepted, `validate` writes `leg/attempt.json` with this run ID, attempt, job, leg, check-run ID and head SHA, even for an empty leg.
A reader can distinguish a replaced artifact from the attempt it meant to read.

`prepare` installs only what the selected tests need: user-namespace permission, checkout dependencies, tool modules, additional Postgres services and smoke images.
No step condition reads a part file; preparation decisions stay inside the script.
The arm64 legs restore go-daemon and the elan home before tests can write them.
All legs use setup-bazel's shared repository cache and S3 remote cache, with no Bazel disk cache or disk-cache fill.
The actual repository-cache and remote-cache behavior is described in [the cache notes](ci-caches.md#the-bazel-caches).

## Restore ordering

An extracting cache restore runs before every step that can write a path it restores, including a test or script that starts host Go.
Go extracts module files read-only, so a later restore over them reports `Cannot open: File exists` and is treated as a miss.
A `lookup-only` step extracts nothing and is not subject to that ordering.
The arm64 go-daemon restore precedes setup-bazel and every module download; the frozen rc passes its fixed cache path to the tests.

## Declared runtime inputs and the frozen rc

After services start, `service` writes `$RUNNER_TEMP/runtime.bazelrc` once.
`runtime-inputs services` records service images and settings, including supplied manual-service inputs and a prepared pg-stat-statements service where present.
The step appends existing pre-freeze collectors and, on arm64, `GOCACHE` at the fixed restored path.
Runner executable and library bytes are declared by `runtime-inputs runner`.
The caller's whole workflow file is not a runtime dependency and is not hashed into test identity.
Target data, tools, arguments and execution configuration remain Bazel inputs.
Uncovered host, browser-payload, Docker/kernel and test-owned service dependencies remain `external`; a declared subset is no proof that those dependencies are covered.

Every collected line must be a `test:ci --<option>=<value>` line and no test environment name may be set twice.
`LEGION_RUN_FUZZ_ITERS` and `LEGION_KEPT_PROPERTY_RUNS` come from the test steps' event-derived environment, never this rc.
The service step makes the file read-only and records its SHA-256 in `leg/runtime.bazelrc.sha256`.
Both ordinary and fresh execution use this same frozen configuration.

## Execution, evidence and verdict

`ordinary` runs `bazel --bazelrc=$RUNNER_TEMP/runtime.bazelrc test --config=ci` over the exact part.
A dispatch with `fresh: true` adds `--nocache_test_results` without changing selection.
On a merge-bot staging push the ordinary run also keeps its compact execution log for retry evidence.
The script records Bazel's exit status and continues so evidence can be kept and the verdict can judge the BEP.

`evidence`, under `always()`, copies each result's test.log, test.xml and test.outputs beside `ordinary/bep.json` before another invocation can overwrite bazel-testlogs.
It writes test-results.jsonl with executed, locally reused or remotely reused provenance.
The upload, also under `always()`, keeps the whole `leg/` directory as `bazel-bep-<job>-<leg>`.
A rerun replaces that leg's artifact with `overwrite: true`; legs not rerun keep their previous attempt's artifact.
If validation fails before a new leg directory exists, no new artifact is uploaded, but the failed job still fails ci-ok.

`verdict` reads `bazel-cache verdict --command test --requested <part>` as JSON, not its exit status alone: PASS, FAIL and INCOMPLETE all return status 0 from that reader.
Only a complete PASS for every requested label succeeds.
A FLAKY result or any failed attempt fails the leg.

## The merge bot's leg evidence

After the ordinary evidence, `attribute` reads the leg's kept events on the group route.
When the ordinary run fails or reports a FLAKY summary, `bazel-replay failed-inputs` writes the failed targets, their graph inputs and any failed spawn keys.
It adds the shared `repositoryinputs.ExecutedByCI` Files and Data and the graph dependencies of its Tools to each failed target; it does not mark every workflow directory global.
A missing or unreadable tool or closure makes that evidence incomplete.
On a staging push, `bazel-replay executed-targets` also writes each test's spawn keys and cache-hit facts from the compact log.
Neither writer runs a second test or caches a verdict.

Each file uploads separately under the job's check-run ID, which differs between attempts, and is retained for 14 days.
The writer step and both uploads use `!cancelled()` and `continue-on-error`, so their failures do not directly change the verdict.
The writer's ten-minute timeout still counts against the enclosing job limit; a job that times out before its verdict is unexplained, never a passing leg.
The `bazel-bep-*` artifact keeps its own name and may be replaced on a rerun; `attempt.json` identifies the attempt that wrote it.

## Scheduled ordinary and fresh comparison

Only scheduled main runs `daily`: an ordinary cached run followed by a fresh run of that leg's `daily-compare` tests with every cache read disabled.
Before starting it, the leg verifies that runtime.bazelrc still has the SHA-256 frozen by `service`.
It compares the ordinary and fresh BEPs with `bazel-cache daily` once.
An empty daily set writes `leg/daily/empty` and invokes neither the fresh run nor the comparator.
When a daily pair is owed, the leg requires a complete PASS from both BEPs and comparator status 0.
The artifact holds `ordinary/`, `fresh/` and `daily/` together so the comparison can be read from the actual executions.
