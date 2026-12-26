# Which tests a CI job ran

On a GitHub pull request, `ci` builds affected targets and runs affected small tests.
The `bazel-bep` artifact contains `bep.json`, Bazel's Build Event Protocol (BEP) records.
Each `testSummary` event names the target and its overall status.
Each `testResult` event names the target, run, shard and attempt.
`cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.
Cached reports describe the earlier execution, not a test run on this pull request.

The artifact puts `test.log` and `test.xml` for failed attempts under `failed-tests/` and available XML reports for passing attempts under `test-reports/`.
For a local run, Bazel writes these files under the directory reported by `bazel info bazel-testlogs`.
For a benchmark part such as `pmdoc_bench_test`, `test.xml` can list benchmarks as errors with `failures="0"`; use Bazel's target status instead.

## Failed targets and interruptions

Download `bazel-bep` from the run and read `ci-failed-targets.json` for the last Bazel invocation.
The `ci` job publishes it for pull requests and merge-bot staging pushes, and `main-cache` publishes it for pushes to `main`.
The record is diagnostic evidence, not a queue verdict or a replacement for the exact query's target list.
A job killed before it can upload anything has no record.
An absent artifact or an artifact without `ci-failed-targets.json` means the result is unknown, not an empty failure list.

Version 1 records `producer`, `run_id`, `head_sha` and `base_sha` (null if the job did not find a base).
For the producer `github-actions`, `run_id` is `<repository>/<run ID>/<attempt>/<job>`.
Readers must match the producer, run and revision and reject versions they do not know.
The reader rejects a stream whose Bazel `COMMIT_SHA` metadata disagrees with `head_sha`.
`command` identifies `build` or `test`, or is null before Bazel starts.
`termination` is `exited`, `timed_out`, `interrupted` or `not_started`; `exit_code` is the observed code when available.
`event_file` is `complete`, `incomplete` or `missing`.
`complete` describes the event stream, not how many requested targets ran.
An exited Bazel client with a cut event file can still report a confirmed result from the readable prefix.
An interrupted or timed-out client cannot attest its file, so no event in it counts, even if Bazel later appends a failure and a finish event while the runner tears down Docker.

`failed_targets` lists confirmed `test_failure` and `build_failure` rows by label, configuration and Bazel status.
`test_summaries` includes judged Bazel statuses, including `FLAKY` separately from a target failure.
`unjudged_targets` lists explicit aborts and test summaries that did not give a test verdict.
`tests_judged` counts observed target and configuration pairs with a judged test summary; it is a lower bound when the event file is incomplete, or null when an incomplete test invocation yielded no trusted summary.
A timeout in `build` reports `tests_judged: 0` because the test command did not run.

`test_attempts` identifies each observed attempt by label, configuration, run, shard and attempt, with its Bazel status, cache provenance and the report URIs Bazel emitted.
Where available, `xml_path` points to the collected XML, and `case_signals` preserves the XML's retry and failure markers and any case file or line it names.
`case_evidence` distinguishes `framework_retry`, `case_failure`, `all_cases_skipped`, `no_cases`, `missing_xml`, `unreadable_xml` and `reported_cases`.
When configurations share the same attempt numbers, the collector separates their reports by configuration; use `xml_path` to locate the report.
An XML file over 16 MiB or one that declares a document type is `unreadable_xml`.
`reported_cases` does not prove an uncached first-attempt pass; a reporter can omit retry history.

The same reader accepts a gate partition's event file and independently observed Bazel exit:

```sh
python3 .github/scripts/ci-failed-targets.py group.bep.json ci-failed-targets.json \
  --head-sha "$head" --base-sha "$base" --command test --termination exited \
  --exit-code "$bazel_exit" --producer group-gate --run-id "$partition_run" \
  --xml-index test-xml-index.json
```

The optional XML index maps each `test.xml` URI from the event file to the actual collected file, by a path relative to the index.
Pass `--termination timed_out` or `--termination interrupted`, not `exited`, if the runner stopped the command or did not observe an orderly exit.
For the predecessor, pass its own event file, revision and run identity; never fill these from the candidate's event stream.

## Build failure observations

The offline SDK repository fetch reports bounded phase and input identities when its subprocess fails, including the helper stages and the outer archive step.
Its diagnostics stay outside the exported fetch archive; the native 300-second payload timeout and proxy refusal accounting stay unchanged.
Input identities are hashes, not copied manifest contents, request URLs or environment variables.
Missing, unreadable, oversized or time-limited observations are incomplete evidence, not an empty result.
The fetch emits no diagnostic dump on success.

The Bun output wrapper records install publication and payload boundaries on stderr.
The OMP cache preparer separately records native-cache preparation, direct models-process exit observation, stderr-drain completion and complete parse retention.
Native-cache preparation includes locking, validation and publication, not only extraction.
Complete parse retention includes its existence check, normalization and size marker.
The models exit record retains Bun's raw exit and signal fields without identifying a signal sender.
An absent marker, exit 143 or null signal field does not identify a timeout cause.
These fixed-count observations change no command, child timeout or cache assertion and are not written into cache artifacts.

The CI disk observer reserves a fixed 99 KiB pressure record before the build.
Low free space or inodes trigger one bounded directory sample without stopping the build.
Partial counts, missing roots and unmeasured rows remain explicit.
Parent context totals and paths that share hardlinks are not disjoint usage totals.
The observer resolves command-line roots and can follow their symlinks.
Its sample and command limits do not guarantee interruption of blocked filesystem I/O.
The before, observe and after commands use the candidate checkout's observer, while the build executor stays in the target checkout.
The workflow records the observer revision and digest before reservation.
A missing observer supplies no directory or pressure observation.
The reserved record can survive a local allocation failure, but summary writes and artifact uploads can still fail.
The before-build free-space reading is retained in the existing BEP artifact when collection succeeds.

A successful later build is not evidence of the earlier failure's cause or a functional repair.

## Cache and reruns

Declared test data affect Bazel's cache key.
When a test needs only a few rows of `.github/ci-tools.yaml`, it can declare a `ci_tools_excerpt` (`bazel/ci_tools_excerpt.bzl`) instead of the whole file.
Changing an unrelated row can still make bazel-diff select the test, but Bazel can reuse its result if the excerpt and other inputs are unchanged.
The fixed system path and `LEGION_PLATFORM` identify permitted host programs for cacheable host tests.
Declared tools enter the key through their runfiles.

To rerun particular targets from the checked-out commit without using cached test results:

```sh
events=$(mktemp)
bazel test --config=ci --nocache_test_results \
  --build_event_json_file="$events" \
  //bazel/go:go_name_lists_test //tools/tagged-tests:tagged-tests_test
```

Build inputs can still come from Bazel's cache.
The event file has the same records as `bep.json` in the pull-request artifact.
Separately, the merge bot runs `bazel test //...` and publishes `legion/full-suite` for the exact tree it tested.
