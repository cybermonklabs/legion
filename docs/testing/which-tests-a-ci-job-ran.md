# Which tests a CI job ran

On a GitHub pull request, the required `ci` check runs the changed modules' vets and the small, non-manual tests in each changed Bazel package.
The nearest `BUILD` or `BUILD.bazel` above a changed path determines its package, including for deletions and both sides of a rename.
The comparison base's `.github/scripts/ci-required.py` lists the module vets and names each test it omits because it fails on `main`.
For `tools`, `scripts/nats-census`, `scripts/red-at-base`, `packages/envoy/alerts/check` and `packages/envoy/infra/frontdoor-tailscale/servetest`, look for `go list` and `go vet` in the selection step rather than in Bazel's test reports.
The commands run in the changed module with the workspace disabled, even when there are no Bazel test labels.
The check fails if the package list is empty or either command fails.
Remove a label from `KNOWN_FAILURES` with its repair.
For a package named in `LARGER_REQUIRED`, the required check also runs that package's medium, large and enormous non-manual tests.
The required check fails if a required test from the comparison base still exists under the same rule label but is no longer a small, non-manual test.
Keep a small test at that label and add larger coverage under a new label, or first get an exception for that exact label reviewed and merged separately in `DEMOTION_EXCEPTIONS` on `main`.
The check reports removed or renamed tests without blocking the change.
For a nonempty selection, both package checks require a complete Bazel event file and one passing attempt per shard for each selected test in the configuration Bazel announced.
They reject `FLAKY` and retries even when the final attempt passed.
The separate `Full CI` workflow has two jobs, neither required for merging.
`Larger package tests` runs the non-manual medium, large and enormous tests of the changed packages without omissions for failures on `main`.
`Full selection` keeps the affected small tests, including those omitted from the required check, and checks the test inventory.
It builds what the affected small tests need, runs those tests and then builds the other affected targets.
Each build stops at its first error, but the job keeps that failure and uses the remaining time for the later steps.
A merge-bot staging push and a push to `main` build first, and run the tests only after a build without a failure.
The `bazel-bep` artifact contains Bazel's Build Event Protocol (BEP) records: `bep.json` for the tests and `build.json` for the build.
In `Full CI`, download `bazel-bep` for `Full selection` and `bazel-bep-larger` for `Larger package tests`.
If a pull request's first build did not pass, `test-build.json` holds its records.
If a pull request affects `//bazel/go:check_go_work_sum`, `Full selection` runs that test in a command of its own after the small tests, and `go-work-sum-bep.json` holds its records.
On any other run, after a build that let no test start, `bep.json` holds the build's records.
Each `testSummary` event names the target and its overall status.
Each `testResult` event names the target, run, shard and attempt.
`cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.
Cached reports describe the earlier execution, not a test run on this pull request.

The artifact puts `test.log` and `test.xml` for failed attempts under `failed-tests/` and available XML reports for passing attempts under `test-reports/`.
The artifact of `Full selection` holds neither file for `//bazel/go:check_go_work_sum`; if that test fails, its output is in the job's log.
For a local run, Bazel writes these files under the directory reported by `bazel info bazel-testlogs`.
For a benchmark part such as `pmdoc_bench_test`, `test.xml` can list benchmarks as errors with `failures="0"`; use Bazel's target status instead.

## Slow test cases

After the tests, `ci` runs the comparison base's `bazel/slow_tests.py` on the collected reports.
It refuses a test case over 60 seconds that the tested tree's `bazel/slow-tests.tsv` does not allow, also when the result came from the cache.
If a target passed and its report is missing, is unreadable or holds no case, the step judges the time of the whole attempt.
If Bazel failed the target, the step names such a report and does not judge it.
This step fails the job on its own, and does not change the result of `Build and test`.

## Failed targets and interruptions

Download `bazel-bep` from the run and read `ci-failed-targets.json` for the tests and `ci-failed-targets-build.json` for the build.
If a pull request's first build did not pass, `ci-failed-targets-test-build.json` describes it, and `ci-failed-targets.json` also names its failures.
`bazel test` takes the same selection, retries failed prerequisites and builds any that the first build did not finish.
If that second attempt succeeds, the job still fails, and the target's row has the phase `test-build`.
If `Full selection` started the command for `//bazel/go:check_go_work_sum`, `ci-failed-targets-guard.json` describes it, and `ci-failed-targets.json` also names its failures, with the phase `guard`.
So `ci-failed-targets.json` can name a failure although its own `exit_code` is 0.
After an interruption or a passed deadline, no later command starts.
On any other run, after a build that let no test start, `ci-failed-targets.json` describes the build and is the only record.
The `ci` job publishes it for pull requests and merge-bot staging pushes.
For a push to `main`, each `main-cache` job publishes the record of its part of the targets as `bazel-bep-<part>`, and `run.env` and `parts/` in the `selection` artifact name the comparison base and each part's targets.
The record is diagnostic evidence, not a queue verdict or a replacement for the exact query's target list.
A job killed before it can upload anything has no record.
An absent artifact or an artifact without `ci-failed-targets.json` means the result is unknown, not an empty failure list.

Version 1 records `producer`, `run_id`, `head_sha` and `base_sha` (null if the job did not find a base).
For the producer `github-actions`, `run_id` is `<repository>/<run ID>/<attempt>/<job>`; the parts of a push to `main` share it, and the artifact's name tells them apart.
Readers must match the producer, run and revision and reject versions they do not know.
The reader rejects a stream whose Bazel `COMMIT_SHA` metadata disagrees with `head_sha`.
`command` identifies `build` or `test`, or is null if that command did not start.
`termination` is `exited`, `timed_out`, `interrupted` or `not_started`; `exit_code` is the observed code when available.
With `timed_out`, `exit_code` is 124, or 137 if Bazel did not stop within 5 seconds and was killed, or null if the job could not write it.
A client that something else killed is `interrupted` with 137.
A command that did not reach the deadline and whose exit code the job could not write, as on a full disk, is `interrupted` with a null `exit_code`, even if it ended by itself and later commands ran.
`event_file` is `complete`, `incomplete` or `missing`.
`complete` describes the event stream, not how many requested targets ran.
An exited Bazel client with a cut event file can still report a confirmed result from the readable prefix.
Bazel can outlive an interrupted or timed-out client and append a failure while the runner tears down Docker.
So only the events that were in the file when the step ended count.
If the job did not save the file's size at that moment, no event counts.
`events_read` is false if no event of the file counts: then an empty list does not say that nothing failed.

`failed_targets` lists confirmed `test_failure` and `build_failure` rows by label, configuration and Bazel status.
The `phase` of a row is `test-build` for a pull request's first build, `test`, `guard` or `build`.
A build failure that `bazel test` repeats has one row, with the phase `test`.
`Full selection` writes its records after the tests, after the command for `//bazel/go:check_go_work_sum` if that ran, and again at its end.
If a later write cannot read the whole event file of a command, because it was cut or removed, it keeps the failed targets and the first error that an earlier write named for that command.
`first_error` has the phase and the text of the first error that Bazel printed, with the output of the action that failed.
It is null if there is none: Bazel prints no such text for a failed test.
The text can also hold the log of a test that failed at the same time, and it ends early if the action printed a line that starts like one of Bazel's own, such as `INFO` or `Target`.
A text over 4,000 characters loses its middle.
`test_summaries` includes judged Bazel statuses, including `FLAKY` separately from a target failure.
`unjudged_targets` lists explicit aborts and test summaries that did not give a test verdict.
`tests_judged` counts observed target and configuration pairs with a judged test summary; it is a lower bound when the event file is incomplete, or null when an incomplete test invocation yielded no trusted summary.
The record of a build reports `tests_judged: 0`.
On a pull request it lists each target that the build did not finish after its first failure as `ABORTED:INCOMPLETE`.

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
Then `--stopped-at` gives the event file's size at the stop, and without it no event counts.
For the predecessor, pass its own event file, revision and run identity; never fill these from the candidate's event stream.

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
