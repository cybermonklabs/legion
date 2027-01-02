# Which tests a CI job ran

On a GitHub pull request, the required `ci` check runs the changed modules' vets and the small, non-manual tests in each changed Bazel package.
The comparison base's `.github/scripts/ci-required.py` also lists the checks that `CONTRIBUTING.md`, under "Pull requests and merging", says it adds to every pull request.
A build failure stops that job's remaining tests.
A test failure does not: the job's other selected tests still run within its time limit.
On a split pull request, the other groups continue.
Only tests that finish have results.
The nearest `BUILD` or `BUILD.bazel` above a changed path determines its package, including for deletions and both sides of a rename.
A changed changelog entry (`.changes/unreleased/<entry>.yaml`) is the exception if the comparison base's `.github/changelog-packages` names its package and the entry is a regular file before and after the change, where it exists.
For that path the check runs `//:changelog_fragments_test`, and neither the package's tests nor its module's vets; each other changed path still selects its own package.
Changing either BUILD filename, or another file Gazelle reads, also selects the root Gazelle test.
Changing a Markdown file directly under `.dispatch/architecture` selects `//packages/envoy/internal/dispatch/architecture/notes:notes_front_matter_test`.
The comparison base's `.github/scripts/ci-required.py` lists the module vets and names each test it omits because it fails on `main`.
For `tools`, `scripts/nats-census`, `scripts/red-at-base`, `packages/atefake`, `packages/envoy/alerts/check` and `packages/envoy/infra/frontdoor-tailscale/servetest`, look for `go list` and `go vet` in the selection step rather than in Bazel's test reports.
The commands run in the changed module with the workspace disabled, even when there are no Bazel test labels.
A change of `go.work` runs them in each of those modules but `servetest`, whose Go does not come from that file.
The check fails if the package list is empty or either command fails.
Remove a label from `KNOWN_FAILURES` with its repair.
To take one of the checks that the selector adds to every pull request out while it fails on `main`, follow `CONTRIBUTING.md`.
The required check fails if a required test from the comparison base still exists under the same rule label but is no longer a small, non-manual test.
Keep a small test at that label and add larger coverage under a new label, or first get an exception for that exact label reviewed and merged separately in `DEMOTION_EXCEPTIONS` on `main`.
The check reports removed or renamed tests without blocking the change, except for the tests that `RELATED_TESTS` and `DISTANT_TESTS` name and the Gazelle and architecture notes tests described below.
`CONTRIBUTING.md` says how to remove or rename a test in either.
When a change selects a test that `RELATED_TESTS` names (`CONTRIBUTING.md` says which changes select them), the check also fails if the change removes that test's package, unless `DEMOTION_EXCEPTIONS` names that test, or if Bazel does not list that test as a small, non-manual test.
It also fails if a change selects the census part and the census package does not exist.
Bazel need not list a label that `DEMOTION_EXCEPTIONS` names.
The census part's own check fails unless the part ran `TestTheIssueKeyCensusPartsHoldEveryRow` by that name.
The selector requires a small, non-manual test at the Gazelle and architecture notes labels when it selects them.
It also refuses to remove or demote an existing small test at either label when its own package changes.
An entry in `DEMOTION_EXCEPTIONS` does not exempt either test, and an entry in `KNOWN_FAILURES` omits it from the run without removing this protection.
To rename one, first add the new test beside the old one and change `GAZELLE_TEST` or `NOTE_CHECK` in `.github/scripts/ci-required.py`.
For a Gazelle rename, update the failure log reader in `packages/envoy/cmd/merge-bot-check/failed_target_records.go` in that first merge to read the new label as well as the old one.
Remove the old test in the second merge.
For a nonempty selection, both package checks require a complete Bazel event file and one passing attempt per shard for each selected test in the configuration Bazel announced.
They reject `FLAKY` and retries even when the final attempt passed.
The first `package-part` job of the required check, or `ci` when the run has no parts, checks the test inventory against the comparison base.
A pull request from a branch of this repository, other than Dependabot's, has no parts unless the repository variable `LEGION_PLAN_PULL_REQUESTS` is `true`: `ci` runs its whole selection.
Except on a pull request whose Build and test runs on the build service, a failed inventory check stops that job before its tests.
On such a pull request the check runs beside Build and test instead: the job waits for the check after Build and test ends, and fails if the check failed.
A pull request whose merge changes daemon migrations (`packages/daemon/internal/store/migrations`) or the rollback check itself (`CHECK` in `.github/scripts/ci-daemon-rollback.py`, and the step of `ci` that waits for the run) also needs the `Daemon rollback` workflow (`.github/workflows/daemon-rollback.yaml`), the check that Release Packages runs after the merge.
As its last step, after the test reports are uploaded, `ci` waits for a run of that workflow for the same pull request number and head commit.
It judges that run's newest attempt, and waits again when a re-run of the run starts while it reads the result.
The `plan` job must pass, along with `static check`, `replay from the published release` and `replay of this merge's tests`.
`ci` reads those job names and the run's title from the merge's copy of the workflow, the copy that the run uses.
On any other pull request `ci` waits for nothing.
The script `.github/scripts/ci-daemon-rollback.py` decides which jobs a merge needs.
The separate `Full CI` workflow is not required for merging: a red or missing `Full CI` result blocks no pull request.
`Larger package tests` runs the non-manual medium, large and enormous tests of the changed packages without omissions for failures on `main`.
For a changed package of Dispatch's API, `packages/envoy/internal/dispatch/api/<subject>` or one below it, it also runs those tests of `api/tests/<subject>`, and for a change in `api/core` or in the root of `api` those of `api/tests/requests` and `api/tests/routes`; `API_SUBJECT_TESTS` in `.github/scripts/ci-required.py` names the subjects with more than one test package.
It also runs those tests of each package that depends on the change by one step of Bazel's rule inputs, as `dependent_packages` in `.github/scripts/ci-required.py` reads them from Bazel's graph of the tested merge.
A rule has changed when it reads a changed, added, or deleted file label, or reads a label in a removed package.
Every rule in a new package or a package with a changed `BUILD` file counts, as does every rule in the package that still owns a deleted file’s path.
When a surviving file moves to another package, a rule in its old package that read it at the comparison base also counts.
A package depends on the change when one of its rules has changed or reads a changed rule.
For example, a change to `packages/daemon/internal/procgroup` also runs the medium tests of each package with a rule that reads procgroup's library, such as `packages/daemon/internal/launcher` and `packages/daemon/internal/leakguard`.
A test of such a package that is tagged `exclusive-if-local` stays out, since it runs alone where Bazel cannot run it remotely, and the selection step names it after `Runs alone, so left out:`; a changed package's test with that tag still runs.
The walk follows rule inputs only: a `.bzl` file that a rule names as an input counts, and a `load()` of one does not, and a rule that names only an output file of a changed rule, and not the rule, is not found.
A rule that loses a deleted file from its inputs when a new package appears around the file is outside this walk.
The selection fails when Bazel's graph has no rule, no rule inputs, or no `BUILD` file of a package of the tested tree that `//...` covers; that check shows that each package was read, not that each rule's inputs are complete.
The selection step runs the comparison base's `.github/scripts/ci-required.py`, so a change to this selection takes effect for the pull requests whose base holds it.
Where it signs in to the build service, it also runs there the shards of the daemon test that `RUNNER_BOUND` in `.github/scripts/ci-larger-parts.py` names, and its log says `Judged here`.
Elsewhere, as on a fork's pull request, it leaves them out, because one GitHub runner cannot finish them before its time limit: its log warns that they are not judged and need the build service, and `not-judged.txt` in `bazel-bep-larger` lists them.
It runs when a pull request is opened or marked ready for review, or when the `full-ci` label is added to a pull request that is not a draft; a later push alone starts no run, so to test a later head, add the `full-ci` label.
On a draft, and when a label other than `full-ci` is added, no job of `Full CI` runs, even if the pull request has the label.
On the events above, when the pull request carries that label, the first job, `Find an earlier Full CI run`, removes it (if it cannot, its log warns; remove the label and add it again) and skips `Larger package tests` when an earlier run of the same merge commit of the head and base is still running or has a result, and names that run; if it cannot read the earlier runs, the tests run.
Without the label, that job skips and `Larger package tests` starts at once.
After merging, `Main cache` checks the test inventory and runs the affected tests of every size, including those omitted from the required check.
It leaves out only the tests in `bazel/main-run-exceptions.tsv`, each with its reason there.
It runs the affected shards of the daemon test, at most 14 to a job, in the jobs `runner-bound-1` to `runner-bound-K`.
A merge-bot staging push and a push to `main` build first, and run the tests only after a build without a failure.
The `bazel-bep` artifact contains Bazel's Build Event Protocol (BEP) records: `bep.json` for the tests and `build.json` for the build.
On a pull request, download `bazel-bep` from `CI`, and `bazel-bep-larger` from the `Full CI` run whose `Larger package tests` tested that head.
On a staging push or a push to `main`, after a build that let no test start, `bep.json` holds the build's records.
Each `testSummary` event names the target and its overall status.
Each `testResult` event names the target, run, shard and attempt.
`cachedLocally` and `executionInfo.cachedRemotely` distinguish cached results from tests that executed.
Cached reports describe the earlier execution, not a test run on this pull request.

The artifact puts `test.log` and `test.xml` for failed attempts under `failed-tests/` and available XML reports for passing attempts under `test-reports/`.
For a local run, Bazel writes these files under the directory reported by `bazel info bazel-testlogs`.
For a benchmark part such as `pmdoc_bench_test`, `test.xml` can list benchmarks as errors with `failures="0"`; use Bazel's target status instead.

## Slow test cases

After the tests, `ci` runs the comparison base's `bazel/slow_tests.py` on the collected reports.
A case's limit is its row in `bazel/slow-tests.tsv`, or 60 seconds when no row applies.
The case cap that a Go or Bun test action selects can lower that limit, never raise it.
A Playwright try's limit is the lower of its row and the effective timeout of that try.
A command case, the one case of a command report (a `command` suite that holds one `command` case, as a command-result writer writes it), with no row may take up to the `legion.command-deadline` its report records, where that is over 60 seconds.
A row decides a command case, whatever deadline its report records.
These checks apply to cached reports too.
The step reports a passing attempt as unreadable when its report is missing, malformed, or contains no runner cases.
CI keeps native Go case files beside the corresponding XML.
A Go case's time is its native case file's seconds, less the time it waited for a slot that other tests share.
Without a case file for it, the step uses the Go XML time, or the longest case of its suite when `test.log` is missing or holds the Go runner's own framed `=== PAUSE` line for the test, and names a missing log.
A missing or malformed case file gives a warning, and the XML time stays.
Bazel's own placeholder report counts only when the attempt's complete `go-cases.jsonl` timed a case, or when the action declares the native Go case adapter and a native case file at the top of the attempt's `casecap` outputs timed a case; every such file of a passed attempt must be complete.
The step also reads each native Go case file, `go-<n>.jsonl`, that Bazel lists among an attempt's outputs, in a Bun action as in a Go one.
For an unreadable failed attempt in a failed target, it names the attempt and leaves its timing unjudged.
The timing step can fail the job independently of `Build and test`.

## Failed targets and interruptions

Download `bazel-bep` from the run and read `ci-failed-targets.json` for the tests and `ci-failed-targets-build.json` for the build.
In older `Full selection` jobs, `ci-failed-targets-test-build.json` describes a failed prerequisite build and `ci-failed-targets.json` also names its failures.
If that job ran `//bazel/go:check_go_work_sum` separately, `go-work-sum-bep.json` holds its events and `ci-failed-targets-guard.json` describes the command.
The combined `ci-failed-targets.json` can name a failure in the `guard` phase even when its own `exit_code` is 0.
After an interruption or a passed deadline, no later command starts.
On any other run, after a build that let no test start, `ci-failed-targets.json` describes the build and is the only record.
On a staging push or an unsplit pull request, `ci` publishes the record.
On a split pull request, from a fork, from Dependabot, or without the build service while `LEGION_PLAN_PULL_REQUESTS` is `true`, each `package-part` job publishes `bazel-bep-part-<attempt>-<part>`.
Its `part.json` lists the assigned tests, even when the list is empty.
For a nonempty list, use `bep.json` to check what actually ran.
Each `package-part` job that passes also publishes `ci-report-part-<attempt>-<part>`, which the `ci` job checks in place of the record.
It holds the same `part.json` and, for a nonempty list, a `bep.json` with only the events and fields that `.github/scripts/ci-package-results.py` reads.
That `bep.json` has no command-line event, and of Bazel's options it keeps only the commit metadata and whether a target file was given.
The `ci` job saves its own selection as `required-targets.txt` in `bazel-bep` and checks it against the parts from that attempt.
When retrying a split run, choose **Re-run all jobs** so that every part reports for the same attempt.
For a push to `main`, each `main-cache` job publishes the record of its part of the targets as `bazel-bep-<part>`.
In the `selection` artifact, `parts/` names each part's targets.
Its `run.env` names the comparison base as `LEGION_BASE_SHA`, the start of the selection as `LEGION_SELECTION_BASE_SHA`, the attempt of `select` that published it as `LEGION_SELECTION_ATTEMPT`, and the parts as `LEGION_PARTS`.
The comparison base is the newest first-parent commit whose run passed, so a check that compares with the base sees every change since that pass.
The selection starts at the newest later commit whose run published a complete selection, whatever the run's result.
It adds every package of that run's parts that did not pass in or after the attempt of its `select` job.
A run that published no selection tested nothing, so the older run's range covers its commits.
The run tests every target if that selection has expired, cannot be read or does not match its run's jobs, or if a later run ran parts without a selection that GitHub lists.
If the inventory check fails on `main`, the parts still run when `select` publishes the selection.
The failed inventory check keeps the run red, and the next run's inventory check still compares against the newest commit whose inventory check passed, until a commit repairs the findings.
The record is diagnostic evidence, not a queue verdict or a replacement for the exact query's target list.
A job killed before it can upload anything has no record.
An absent artifact or an artifact without `ci-failed-targets.json` means the result is unknown, not an empty failure list.

Version 1 records `producer`, `run_id`, `head_sha` and `base_sha` (null if the job did not find a base).
For the producer `github-actions`, `run_id` is `<repository>/<run ID>/<attempt>/<job><suffix>`.
The suffix is everything after `bazel-bep` in the artifact name, or empty for `bazel-bep` itself.
For example, on a push to `main`, the record in `bazel-bep-layout` has a `run_id` that ends in `/main-cache-layout`.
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
The `phase` of a row is `test` or `build`, or in older jobs also `test-build` or `guard`.
A build failure that `bazel test` repeats has one row, with the phase `test`.
The older `Full selection` job wrote its records after the tests, after the separate workspace check if it ran, and again at its end.
If a later write cannot read the whole event file of a command, because it was cut or removed, it keeps the failed targets and the first error that an earlier write named for that command.
`first_error` has the phase and the text of the first error that Bazel printed, with the output of the action that failed.
It is null if there is none: Bazel prints no such text for a failed test.
The text can also hold the log of a test that failed at the same time, and it ends early if the action printed a line that starts like one of Bazel's own, such as `INFO` or `Target`.
A text over 4,000 characters loses its middle.
`test_summaries` includes judged Bazel statuses, including `FLAKY` separately from a target failure.
`unjudged_targets` lists explicit aborts and test summaries that did not give a test verdict.
`tests_judged` counts observed target and configuration pairs with a judged test summary; it is a lower bound when the event file is incomplete, or null when an incomplete test invocation yielded no trusted summary.
The record of a build reports `tests_judged: 0`.
In older `Full selection` jobs it lists each target that the build did not finish after its first failure as `ABORTED:INCOMPLETE`.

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

See [the rerun behavior in the contributing guide](../../CONTRIBUTING.md#pull-requests-and-merging) for how `ci` reads earlier attempts and handles interrupted results.

To rerun particular targets from the checked-out commit without using cached test results:

```sh
events=$(mktemp)
bazel test --config=ci --nocache_test_results \
  --build_event_json_file="$events" \
  //bazel/go:go_name_lists_test //tools/tagged-tests:tagged-tests_test
```

Build inputs can still come from Bazel's cache.
The event file has the same records as `bep.json` in the pull-request artifact.
Separately, the deployment runs [the full suite of `main`](../deployment.md#the-full-run-of-main).
