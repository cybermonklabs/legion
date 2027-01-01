---
title: Test reports
---

A continuous integration (CI) run can report the tests that prove Dispatch checks.
A Bazel test target declares a check with a tag such as `dispatch-check:ACME-12#v-refunds@v17`.
The revision in the tag is the version that last changed the check, not the latest Verification document version.
Read it from the check's `version` field in `GET /api/v2/issues/{key}/checks`.

Dispatch stores each report it takes.

## Repository settings

Dispatch takes reports only for a repository that the `DISPATCH_REPOSITORY_SETTINGS` setting names.
Without the setting, Dispatch refuses every report with `403 REPORT_SOURCE_REFUSED`.
Every Legion daemon must run this release before the setting is set.
An older daemon refuses a `check.state_changed` whose `ci_case` is one of the five `test_*` values below, and gives that event up.
The setting is a JSON object keyed by the repository's `owner/name`:

```json
{
  "example-org/example-repo": {
    "id": 4242,
    "default_branch": "main",
    "publisher": ".github/workflows/test-report.yaml",
    "producers": [
      { "workflow": ".github/workflows/ci.yaml", "timeout": "3h" },
      { "workflow": ".github/workflows/merge-queue.yaml", "timeout": "3h", "merge_group": true }
    ],
    "suite_jobs": []
  }
}
```

- `id` is the repository's GitHub ID.

- `publisher` is the reusable workflow whose job sends the report.

- `producers` are the workflows that call the publisher.
  Only a producer with `merge_group: true` reports a merge group run.

- A producer's `timeout` is how long one run attempt of it may take before its missing report is owed, as a duration such as `3h`.
  Dispatch checks that it is a positive duration.
  It does not yet act on a missing report, and it does not yet read `suite_jobs`.

A pull request cannot change these settings: they are part of Dispatch's deployment.

## Submit a report

The publisher job sends `POST /api/v2/results` with its results token, one report for each run attempt.
The body names `kind` `test_report` and the report's `project`, the key of the project, beside the report's own members.
A body that names no `kind`, or another kind, is `400 INVALID_INPUT`.
A test report has no dry run: a body that names `dry_run` is `400 INVALID_INPUT`, and a `dry_run` query parameter is `400 QUERY_KEY_UNKNOWN`.
Dispatch reads who sent the report from the token's GitHub claims and its own records only.
It does not ask GitHub.
Dispatch takes the report only when all of these are true:

- The token is a results token (else `403 RESULTS_SCOPE_REQUIRED`).

- The body names a `project` (else `400 INVALID_INPUT`) that the token may write.
  A project that the token may not write is `403 PROJECT_SCOPE`.
  A project that does not exist, or a private project that the token's person does not see, is `404 PROJECT_NOT_FOUND`.

- The token's repository is the project's default repository (else `403 REPOSITORY_NOT_THE_PROJECTS`).

- The settings name the repository, and the token's `repository_id` claim is the settings' `id`.

- The token's job runs the publisher at the default branch, and the calling workflow is a producer.

- The run is one of these.
  Any other run gets `403 REPORT_SOURCE_REFUSED`.

  - A `pull_request` run on the pull request's merge ref (`run_kind` `pull_request`).

  - A `push` to the default branch (`run_kind` `main`).

  - A `push` to a merge bot staging branch, at the staging commit that the merge bot recorded for that push (`run_kind` `group`).

  - A `merge_group` run, at a merge group commit that Dispatch recorded from GitHub's `merge_group` event for the run's ref (`run_kind` `group`).
    Until Dispatch records that event, the answer is `503 REPORT_NOT_BOUND`.
    A merge group that only the merge queue's own read recorded does not count.

Beside `kind` and `project`, the report names `repository`, `commit`, `parents`, `run_id`, `run_attempt`, `run_kind`, `event`, `inventory` and `outcomes`.
Its `repository`, `run_id`, `run_attempt`, `event` and `run_kind` must match the token's run (else `403 REPORT_NOT_THE_RUNS`).
Its `commit` is the commit the run tested, which is the token's `sha` (else `403 COMMIT_NOT_THE_RUNS`).
Dispatch refuses a member it does not know, at any depth, with `400 INVALID_INPUT`.

A pull request's run tests GitHub's merge commit M.
Its report names M's two parents in `parents`: the base commit, then the pull request's head H.
Dispatch binds the report to H only when it recorded the token's check run on H (else `403 CHECK_RUN_NOT_THE_RUNS`, or `503 CHECK_RUN_UNREADABLE` while the check run is not recorded) and recorded H as a head of the pull request (else `503 REPORT_NOT_BOUND`).
Dispatch stores the pull request's number, read from the merge ref, with the report.
No other kind of report has one.

## The declaration list

The `inventory` holds every declaration in the tested tree, including targets the run did not run:

- `tree` is the tested Git tree.

- `files` lists each file that the producer read for declarations, with its Git blob, and `file_count` counts them.
  A file that it read and that holds no declaration belongs in the list too: a list without a file says that the file is not in the tree, and Dispatch then takes each declaration that an earlier list found in that file as removed.

- `declarations` lists each test with its `test_id`, its `file` and the `checks` it proves.
  Each check names its `issue`, `block` and `revision`.
  `declaration_count` counts the checks of all declarations together.

`outcomes` gives the outcome (`pass`, `fail` or `not_run`) of declared tests.
A declared test without an outcome did not run.
Send empty lists when there are no declarations.
A body whose JSON does not fit the schema's types, such as a `files` value that is not a list of objects, is `400 INVALID_JSON`.
A missing list, a count that does not match its list, an outcome of an undeclared test, or a `test_id`, `issue` or `block` longer than 1,024 bytes is `400 REPORT_DECLARATIONS_INCOMPLETE`: an unreadable list is not an empty one.
The answer does not repeat a name that is too long.

## The receipt

The answer is `201` with the report's `report_id`.
Dispatch keeps a valid binding even if it refuses another binding in the same report.
The `refused` list names each declaration Dispatch did not bind.
It does not say why: the check is missing, outside the repository's scope, proved by a named CI job, or in another project, or the declaration names a revision above the check's, which no text of the check has had.
A report binds only checks of the project in its body, which is the project of its results token.
A check of another project is refused even if that project is not private.
The `stale` list names each declaration whose revision is older than the check's current one.
Dispatch keeps it as a declaration.
An identical retransmission returns the original receipt and stores nothing more, even after Dispatch has pruned the pull request head that the report was bound to.
The order of the body's members and the case of `project` do not make a report another one.
If two reports of the same attempt differ, Dispatch keeps both.
Dispatch stores nothing for a refused report.

## How reports decide a check

CI's test reports decide a `before_merge` check that names no CI job and reads no live system, wherever a test declares it.

- At each pull request head, the declaration list folds the pull request's lists at that head and at its earlier heads, from the oldest report to the newest.
  A newer list keeps each test that an older list declared, unless it shows that the declaring file changed: both lists name their tree, the trees differ, and the newer list holds the file at another blob or not at all.

- The check passes at a head only where a report at that head holds every declared test, and each of them passed at the check's revision.
  A failed declared test fails the check; a failure at an older revision of the check fails it only where no report at that head passes it at the current revision.
  Reports that disagree leave it unknown.
  A missing or incomplete report gives no result, and so does a stale one whose tests all passed.

- Where two pull requests of the issue hold one commit, Dispatch asks the reports of each one that the check applies to and whose lists declare it.
  The answer that ranks first answers for the commit: a fail, then reports that disagree, then a stale report, then a test that did not run, then no report.
  The check passes at the commit only where each of them passes it.

- A report tested its own pull request's merge, so a pull request on a branch that the check does not apply to decides nothing of it.
  This holds for the check's state, the results reads, an agent's result's `not_counted`, the carry and the `test_report.recorded` event.

The results reads show the report that decides the check in its `report` member.
The check's state names the answer as its `ci_case`: `test_pass`, `test_fail`, `test_unknown`, `test_stale` or `test_not_run`.
A failed state names its run's log, and the declared tests that failed where a failed CI job's state names the job.
An agent's result of such a check is kept with `not_counted` and does not count, and its carry is refused with `409 CHECK_DECLARED_BY_TEST`.
