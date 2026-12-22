---
title: Test reports
---

A continuous integration (CI) job can report the tests that prove Dispatch checks.
A Bazel test target declares a check with a tag such as `dispatch-check:ACME-12#v-refunds@v17`.
The revision in the tag is the version that last changed the check, not the latest Verification document version.
Read it from the check's `version` field in `GET /api/v2/issues/{key}/checks`.

## Submit a report

Send `POST /api/v2/projects/{key}/test-reports` with a result grant for the GitHub Actions job.
The secrets broker grants access to the reusable `test-report.yaml` job on `main`, called by `ci.yaml`. An ordinary agent token or a job written in `ci.yaml` cannot submit a report.
Before writing anything, Dispatch checks the repository and owner IDs against the project's records and verifies the workflow run, attempt, and sending job with GitHub.
Dispatch records the IDs when an operator sets the default repository. For existing defaults, it fills missing IDs at startup and when GitHub notifies Dispatch of changed repository access.
Dispatch does not fill an ID that conflicts with an identity it already knows for that repository name.
If Dispatch has not recorded the IDs yet, it refuses reports rather than trusting the name alone.
If GitHub cannot answer, Dispatch returns a temporary error and saves no report.

The report names `repository`, `commit`, `run_id`, `run_attempt`, `run_kind` and `tests`.
The `commit` is the exact commit the job checked out:

- `pull_request`: the verified pull request head, not GitHub's temporary merge commit.
- `group`: the commit and run in the merge train's staging record; a branch name alone is not proof.
- `main`: the commit tested by a push or manual run of the CI workflow on `main`.
  A manual run publishes an `event-fields-<attempt>` receipt so Dispatch can verify the run, attempt, requested commit and test selection mode.
  Only a manual `full` run can decide a check for the merged tree. A failure from a manual `labels` run can still conflict with a pass at the same commit.

Each test row names `test_id`, `outcome` (`pass`, `fail` or `not_run`) and `checks`.
Each entry in `checks` names the check's `issue`, `block` and `revision`.
Send the complete declaration inventory, including targets the job did not run.
Send an empty `tests` array only when there are no declarations; an unreadable inventory is not empty.

Dispatch keeps a valid binding even if another binding in the same report is refused.
The response's `refused` list names a test and its binding without distinguishing a missing check, a check outside scope, or a check still proved by a named CI job.
A stale tag remains a declaration but does not give a pass.
An identical retransmission returns the original report ID and adds no evidence.
If authenticated payloads for the same attempt differ, Dispatch keeps both and that attempt cannot give a pass.

## Read a check

A report passes a check only if it includes at least one declaring test and every declaring test passed with the current check revision.
The expected tests are every applicable declaration for the check at that commit, including stale declarations from other kinds of run or other attempts.
The deciding attempt must report a fresh pass for each expected test.
One failure fails the check for that report; an unrun test without a failure leaves it without a pass.
Dispatch never joins partial reports to make a pass.
A pass and a failure that both count at the same commit make the result unknown, even after another attempt passes.
A failure at an older revision stays in history without vetoing a current-revision pass.

Dispatch uses the declaration inventory at the merge commit first, then the staging commit, then the newest pull request head with an accepted report, in push order.
For a pull request in a parent repository that Dispatch learned through a fork, Dispatch matches reports from the fork by exact commit and uses the parent's pull request record for its branch, former heads, and merge commit.
A late report at an older head cannot replace a newer inventory.
Until a newer report removes a declaration, Dispatch retains agent results for that check in history but does not count them.

The issue's results and the Verification tab link to the exact deciding run attempt and show its tests.
They name tests missing from that attempt without taking their verdicts from another run.
If no report counts, they explain why.
Each test shows the revision its tag names and whether that revision is fresh or stale, separately from the test outcome.
