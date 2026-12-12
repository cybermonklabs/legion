# Which tests a CI job ran

Each Bazel unit run of `ci.yaml` runs through `.github/actions/bazel-test` (`bazel test --config=ci`, which sets `GO_TEST_WRAP_TESTV=1` so `rules_go` runs Go tests with `-test.v=test2json` and writes JUnit `test.xml` for Go and Bun targets alike), and uploads `bazel-bep-<job>-<unit>-<leg>` holding the Build Event Protocol file (`bep.json`) and each target's `testlogs/` (`test.xml`, `test.log`, and undeclared outputs).
The producer uploads `configured-plan`: `configured-plan.json` plus each group's immutable label file and digest.
The work artifact also keeps `targets.txt`, `invocation.json` (head, run, attempt, entry and configuration) and the existing native verdict reader's `verdict.json`.
Stable proofs compare the requested groups with their own terminal native evidence, never with whichever artifacts happened to finish.
Missing groups, labels, terminal results or run/head identity refuse the proof; reused passes remain distinct from execution in this job.
The same artifact's `test-results.jsonl` records each BEP result's label, run, shard, attempt, status and `execution`: `executed`, `reused-local` (`cachedLocally`) or `reused-remote` (`executionInfo.cachedRemotely`).
The retained `test.log` and `test.xml` of a reused result describe the earlier execution, not work done by this job.
Only Go results executed in this invocation become test2json `*.jsonl` files under `$RUNNER_TEMP/go-test-events/`, beside `cpu/` in the CPU record jobs.
Each test's `Elapsed` is its own logged duration, while the package terminal's `Elapsed` is that result's BEP `testAttemptDurationMillis` divided by 1000.
Bazel events have no `Time`: the log is converted after execution, so a timestamp would describe conversion, not the test.
The CPU wrapper does not run on a cache hit, so a reused pass contributes no execution events and no CPU seconds to this run.
Where a Go job also uploads `go-test-events-<job id>` (such as `envoy-go`'s CPU record jobs, and any standalone `go test` script), those files hold one JSON object per line, where `<job id>` is the check run id from the jobs API and the job's URL.
Without `-v`, a package that passes prints only its `ok` line, so the job's log names no test and gives no test a time;
`test.log`, `test.xml`, and `*.jsonl` events name each test, its result, and its elapsed seconds.

`.github/actions/bazel-test` hashes the calling workflow file, which each caller passes as its `job.workflow_file_path` through the required `workflow` input, plus `.github/ci-images.yaml` and `.github/ci-tools.yaml` into `LEGION_TEST_RUNTIME_ID`.
The action refuses a missing or empty workflow file.
`.bazelrc` passes that identity through `--test_env` in the ci configuration, so it is an input of every test action that configuration runs, and a service image or tool pin change invalidates cached results even when its connection address stays the same.
An edit to another workflow does not change this job's runtime identity; an edit to either central pin file changes every caller's identity.
The identity only invalidates results: it does not make the result of a test of a server the job starts eligible for reuse, and `.github/ci-notes/ci-caches.md`, "Test-result inputs and execution evidence", says which tests carry `external` for that reason and when one may become eligible.

To read one Bazel leg's logs or one job's `go-test-events` artifact:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep-<job>-<unit>-<leg> -D <directory>
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*.jsonl
```

A test ran and passed in this job only where its own `pass` event is in the execution-event files: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A passed BEP result marked `reused-local` or `reused-remote` is a reused pass, not a test that ran in this job.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (`go test`'s `-timeout`, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.
`gotestsum tool slowest --jsonfile <file> --threshold 1s` lists the tests of one file that took more than one second.

Standalone scripts that invoke `go test` directly (`packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, and `.github/scripts/race_memory.py`) write each run's events to a file of their own under `$RUNNER_TEMP/go-test-events/` when `RUNNER_TEMP` is set, and to a temporary file that they delete when it is not.
`packages/envoy/infra/scripts/quoted-path-control.sh` runs one head-only sample under each TMPDIR forcing (a space, a single quote and a question mark).
When `RUNNER_TEMP` is set, it keeps each sample's events under `quoted-path-control/samples/` with the rest of its record in the artifact's directory `quoted-path-control/`.
Otherwise it keeps the record in a directory it names at the end.
`.github/scripts/go_cpu_record.py` reads only the artifact's top-level `*.jsonl` files, so it does not count these samples as additional job runs.
`bazel/coverage-list.py` walks subdirectories with `rglob("*.jsonl")`, so `--from-run` sees the samples under `quoted-path-control/samples/`.
Do not flatten these records into the top level: the three forcing samples repeat the job's unit tests, which `.github/scripts/go_cpu_record.py` must not count again.
`.github/scripts/ci_workflow_rules.py` (rule 18 of `check-workflow-files.sh`) checks the `go test` lines of any job that runs the results action.
The `gotestsum` and `gotestsum-aarch64` rows of `.github/ci-tools.yaml` pin gotestsum, installed by `.github/actions/install-gotestsum`, which the tool-fallback jobs run (`.github/workflows/ci-job-tool-fallback.yaml` and `ci-job-tool-fallback-arm.yaml`).
On a Linux workstation, download the release tarball from `primary` in the row for your architecture: `gotestsum` for x86_64 or `gotestsum-aarch64` for arm64.
Run `sha256sum` on the entire tarball and compare its output with the row's `digest`.
Only if the digest matches, extract the `gotestsum` member into a directory on your `PATH`.

Anyone can download this repository's artifacts for 90 days, its default retention, and GitHub's log masking does not reach them:
the test logs and events hold every test's output, the `t.Log` lines of a passing test among them.
So a test target or step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.

## Diagnostic-only partial native and runner records

The scratch diagnostic's exact ref, product source, frozen native revision and selected population are pinned by `DIAGNOSTIC_REF`, `SOURCE`, `DIAGNOSTIC_BASE`, `LABEL` and `REQUESTED` in `.github/scripts/pi-ownership-pilot.py`.
The native planner's matching admission in `tools/bazelci/cmd/bazel-shards/plan.go` runs in memory before its normal immutable plan writer.
The pilot's `metadata --bazel-command` accepts only `test` or `build`, matching the frozen capture CLI.
Only the original full Pi Envoy target in its existing x86-64 leg is admitted; the three runtime Go targets are not repeated.
The job's 15-minute deadline, native command, cases, guards, host and Docker restrictions, cancellation statuses and restoration sequence do not change.
Ordinary predicates and fail-open behavior do not change; the original always-run checks can still run.

`.github/scripts/pi-ownership-diagnostics.py` keeps records only under the leg artifact's `ownership/diagnostic-only/`.
No normal verdict reader reads this subtree.
Every record says `diagnostic_only: true` and `verdict: "UNKNOWN"`.
A retained file, a classified runner event or a collector exit of zero proves neither ownership nor a native test, full target or CI pass.
Do not move these files into `testlogs/`, synthesize a `TestResult`, or use them to fill a missing terminal result.
The existing artifact upload retains this diagnostic ref's files for seven days; other refs keep the repository's default retention.

### Declared partial native files

Before execution, the pilot binds the already recorded `pre-test/aquery.json` and the actual execution root.
The root locator lives in a mode-0700 private state directory outside the upload, not in diagnostic records.
The collector selects actual `TestRunner` actions for the exact public label, resolves `outputIds` through `artifacts` and `pathFragments`, and keeps action ordinals and configuration IDs distinct.
It never guesses a `k8` directory and never needs a completed BEP result.
Changed aquery bytes, missing declarations, malformed IDs or paths, missing files and partial files remain unknown.

Only declared `test.log`, `test.xml`, and allowlisted native files under the declared `test.outputs` tree are eligible.
The allowlist covers the package's Bun `test.xml` and `.run`, `.exit`, `.t` sidecars, NATS logs and native launch receipts, and `services-lifecycle.jsonl` and `services-start.jsonl`.
It does not walk arbitrary subtrees or retain runfiles, homes, stores, transcripts, configuration files or keys.
Every directory and file component is checked before a non-following, nonblocking open, then checked again for kind and device/inode identity; only regular, single-link files are copied.
FIFOs, sockets, devices, directories in place of files and hard links are refused.
The receipts list each eligible file's retained byte range, length and SHA-256, or a fixed unavailable/refusal reason.
Nonallowlisted tree entries are counted without publishing their names.

The script's `MAX_ACTIONS`, `MAX_ENTRIES`, `MAX_FILE`, `MAX_TOTAL`, `MAX_JSON` and `MAX_ROWS` constants bound actions, directory listings, retained bytes and aquery input.
Oversized files retain an explicitly marked prefix; growing files and all refusals are marked.
The shell's exit snapshot and the host's final snapshot have separate immutable byte directories and separate manifests.
These are collection bounds, not test timeouts.

The real collector CLI can also inspect a disposable, genuinely cancelled Bazel/Bun `TestRunner`.
Use the real pre-execution aquery and execution root from that same invocation.
For a throwaway label, pass `--label` explicitly; the binding and manifest record that override.
The default label is the full Pi label.
Keep a raw throwaway aquery outside the upload, since it can contain argument and environment values:

```sh
python3 -B .github/scripts/pi-ownership-diagnostics.py bind \
  --out "$out" --state "$private_state" --execution-root "$execution_root" \
  --aquery "$private_aquery" --label "$disposable_label"
# After the real cancelled invocation and its existing cleanup:
python3 -B .github/scripts/pi-ownership-diagnostics.py collect \
  --out "$out" --state "$private_state" --status "$original_status"
```

The automatic pilot omits `--aquery` and uses its existing sanitized pre-test aquery.
`bind` exits 0 for valid locators/declarations and 2 for unknown/refused input.
`collect --status N` returns the original nonzero status unchanged, including 130 and 143, even if collection fails.
For a supplied zero or no `--status`, it exits 0 for an observed/partial collection and 2 if declaration/root collection is unknown.
Omitting `--status` makes a final snapshot and preserves an earlier recorded original status, or null when none was observed; its own exit is a collection status, not a replay of cancellation.
The shell and host diagnostic hooks ignore diagnostic exit statuses and leave the original native, cancellation and cleanup result unchanged.
Normal successful calls print nothing; errors use a fixed unknown message without input values or paths.

`binding.json` records the label, explicit-label flag, timestamp and declared action/configuration/output IDs and relative paths.
`partial-native-exit.json` and `partial-native-final.json` record `original_status`, `collection` (`OBSERVED`, `PARTIAL`, `UNKNOWN`), limits, actions, files, fixed reasons and a snapshot directory when files could be inspected.
Each file has `status` (`RETAINED`, `TRUNCATED`, `UNKNOWN`); retained bytes have their exact length, range and digest, plus source-size/change observations.
Missing Bun `.exit` or JUnit files are not inferred from logs or from another action.
The Bun suffixes come from `REPORT`, `MARKER`, `EXIT` and `PATTERN` in `.github/scripts/bun_test_record.py`.
The pattern sidecar is optional: an absent `.t` stays `status: "UNKNOWN"`, `reason: "unavailable"`, `optional: true`, without making collection `PARTIAL` solely for that absence.
An unsafe or truncated optional file still makes collection `PARTIAL`.
Absence does not establish an unfiltered run or full-target completeness; `verdict` remains `UNKNOWN`.

### Typed runner events and the restriction interval

The runner collector follows `/proc` parent links to the current `Runner.Worker` and derives `_diag` from that worker's executable installation.
It reads only local `Runner_*.log` and `Worker_*.log` files, privately.
It never reads process command lines or environment dumps, copies raw runner logs, or forwards redacted runner text.
The reducer constructs validated UTC timestamps, listener/worker roles, fixed event enums, bounded numeric grace/signal/exit fields, and byte-range digests, lengths and coverage.
It retains no raw message, exception, stack, URL, host, query, argument or environment value, extracted-value hash, credential, runner filename or absolute diagnostic path.
Byte-range hashes cover scanned bytes, not extracted message fields.
No debug flag, HTTP tracing, token or permission increase is needed.

The fixed event templates come from Actions runner commit `d1eb12d4b115c301201de27d667284e1a80f2ab5`.
They distinguish lease-renewal success, renewal error/retry/exhaustion and terminal lease states; message-channel errors and expected local-status cancellation; cancellation receipt and its grace; worker cancellation/shutdown; explicit step timeout and step cancellation; shutdown enums; and process signal/exit mechanics.
Unknown templates and shutdown reasons do not acquire inferred causes.
SIGINT is a cancellation mechanism, not its cause.
Cancellation-grace minutes are not the job's runtime budget.
Request retries or local-token status cancellation alone do not prove a control-connection outage.

The pilot reduces runner logs before installing the unchanged restriction.
Builtin UTC timestamps record the first rule attempt, completion of both families, start of restoration attempts and completion of both restore commands.
No diagnostic reader runs before or between those restore commands.
After restoration and the existing BEP audit and pilot-status recording, the shell reads the interval's accumulated runner records, then collects partial native files.
An `always()` host step reads again after the test step so late Worker timeout/cancellation classifications can be retained.
These observations do not extend a deadline or change restoration order.

`runner-before-restriction.json`, `runner-after-restoration.json` and `runner-post-test.json` contain the phase, observed UTC time, observed interval bounds, fixed reasons, and per-stream numbered byte ranges and typed events.
`connectivity` and `verdict` remain `UNKNOWN`.
Read/classification `coverage` is `UNKNOWN` for missing, unreadable, rotated, truncated, unrecognized or incomplete input.
Ordinary runner lines outside the fixed event catalogue can keep coverage `UNKNOWN`, even when recognized events provide individual positive evidence.
The reader preserves cursors privately, checks file identities and a bounded preceding-byte anchor, and reads new bytes rather than forwarding old text.
Only LF advances a complete-record cursor; CRLF is accepted, bare CR remains input, and a final LF-less tail is explicit.
Absolute `byte_start` and `byte_end` identify scanned ranges; `omitted_prefix_bytes` counts bytes skipped since the verified prior cursor, or zero origin for a new or replaced stream.
Alignment bytes and rotation/truncation gaps are recorded separately.
The reader considers all listener rotations since its baseline.
`MAX_ENTRIES`, `MAX_RUNNER_FILES`, `MAX_RUNNER_BYTES`, `MAX_LINE` and `MAX_EVENTS` bound enumeration, tracked streams, reads, lines and events.
`runner` exits 0 only for observed coverage and 2 for unknown coverage; neither result is a connectivity verdict.

Before a diagnostic CI execution, exercise the real collector against an actual disposable cancelled Bazel/Bun invocation and confirm that the native partial files survived.
Run the isolated controls by filename: `python3 -B .github/scripts/pi-ownership-diagnostics.test.py -v`.
Synthetic log and filesystem controls do not replace that real cancellation exercise.
Then join runner event timestamps and observed restriction bounds with the actual GitHub step start/end timestamps and the reviewed workflow `timeout-minutes`.
A successful lease renewal inside the restriction is positive evidence for that renewal; absence alone is not evidence of an outage or of survival.
Missing cancellation/deadline evidence stays unknown.
If the evidence establishes control-connection loss, obtain review of a restriction-rule design before implementing any such change.
