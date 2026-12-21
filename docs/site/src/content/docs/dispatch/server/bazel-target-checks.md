---
title: Checks a Bazel target proves
---
## Checks a Bazel target proves

A `check` block of a Verification document that names a Bazel test target in `ci_target`, such as `//packages/envoy/cicase:cicase_test`, is proved by the reports CI stored of that target, in place of the CI job a `ci_check` names.
Dispatch derives such a check at each pull request head from the reports stored at that one commit (`citarget.DeriveAt`), and reads no GitHub check run and no job's conclusion for it.
No role records its result: Dispatch refuses one with `409 CHECK_PROVED_BY_CI`, naming the block and the target.

## The check's attributes

`ci_target` names one absolute Bazel test target, never a pattern, and the rules read the label in Bazel's main-repository spelling, so `@@//x:y` is `//x:y`.
`ci_test` names one test case the target reports, and `ci_config` one set of declared `--config` names other than `ci`, such as `race`; each requires `ci_target`.
A check with `ci_target` keeps the other rules of a check CI proves: it names no `ci_check` and no `run`, its `when` is `before_merge`, and it names its `negative_control`.
A document write that breaks one of these rules is refused `400 INVALID_CI_CHECK`, naming the block and the rule (`docs.CICheckRule`), and a stored check that breaks one, or that already holds a recorded result, reads as an ordinary check.

Block schema version 20 reads the three attributes and creates none of them, so a write that first puts one into a document needs a build at version 21 ([Running more than one process](/legion/dispatch/server/processes/), "Stored documents").

## The reports

A target report holds the Bazel records and test summaries of one invocation of one CI job, and a selection report says, for one configuration, which test targets a run reached and which it did not select.
Dispatch stores both append-only in five tables, `ci_target_reports`, `ci_target_rows`, `ci_selection_reports`, `ci_selection_rows` and `ci_report_overflow`, whose triggers refuse every update and delete ([migration `20261221121746`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261221121746_ci_target_reports.up.sql)).
No retention deletes a report or an overflow mark.
`cireports.AppendTarget` and `cireports.AppendSelection` write the reports accepted by the routes below.

Each report keeps the repository name GitHub gave the verified run, and every bound and read compares that name without case.
The store holds at most 64 target rows of one target at one commit (`citarget.MaxTargetRows`) and at most 128 selection reports of one commit (`citarget.MaxSelectionReports`).
A batch past a bound is refused whole, and its transaction commits a permanent overflow mark: one for each target a refused target batch carried, or one for the commit of a refused selection report.
A target batch that observes a target otherwise than its invocation's stored report did is refused, and stores nothing.

Each stored report or overflow mark marks owed, in its own transaction, the check states of every open pull request whose head, or a former head, is that commit (`check_states_owe_pull_request`), so the check states settler derives that head again.
The index `pull_request_former_heads_repo_head` serves that read of the former heads ([migration `20261221121747`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261221121747_pull_request_former_heads_repo_head.up.sql)).

## The report routes

CI writes target observations to `POST /api/v2/projects/{key}/ci-targets` and a selection snapshot to `POST /api/v2/projects/{key}/ci-selections`.
The job sends its GitHub Actions token as a bearer.
Dispatch verifies the token, checks that the run is for the project's default repository, and reads the check run's identity from GitHub.
A pull request run must target the default branch and its head must be in the same repository.
Commit IDs use 40 lowercase hexadecimal characters, or 64 for a SHA-256 repository.
Merge-group runs, scheduled runs and staging pushes under `refs/heads/automation/merge-bot/` report at the commit the token names.
Only a verified staging push can supply `members`.
Each entry names a pull request number and the exact head the staged commit tested.

Only ci.yaml's `selection-report` job can relay a snapshot, and the snapshot must name the `targets` job of that same run and attempt at the same head.
A write returns `201` with the report ID.
A report that would go past the storage bound returns `400 CAP_EXCEEDED` and stores an overflow mark instead.
If GitHub's run or job identity conflicts with the report, Dispatch refuses the write without asking the caller to retry.
`503 CHECK_RUN_UNREADABLE` means Dispatch could not read the identity from GitHub.

`dispatch ci-targets --project ACME --commit 4086481cc79380029ef5fc9c399356917316a22e --target //example:checks_test` lists the stored reports as JSON without needing an existing check.
It calls `GET /api/v2/projects/{key}/ci-targets?commit=<commit>&target=<label>` with the caller's normal project read credential.
It lists only reports that CI stored under the named project for that project's default repository.
Each report shows its job, run, attempt, check run, unit, Bazel configuration, recording time, target observations, and the staging members when they were supplied.
The newest report comes first; no matching report gives `{"reports":[]}`.

## The answer at one commit

`citarget.DeriveAt` reads the rows stored at the one commit, and no other commit's.
A failing report in any configuration fails the check.
Otherwise an overflow mark of the target gives no pass, a pass counts only in the configuration `ci_config` names (in any where it names none), and an incomplete report of that configuration gives no result.
Where no report decides, the commit's newest selection reports answer: a target the run there did not select is `not_selected`, and a target it selected, or one no selection report names, has no result.
Within one job, unit and configuration, the report with the highest verified check-run ID is the newest, across workflow runs and reruns; a run attempt and the order reports arrived in decide nothing.
The description of `GET /api/v1/issues/{key}/results` in the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/) gives every rule, a test case's and an overflow mark's among them.

## Where the answer is read

The results read (`GET /api/v1/issues/{key}/results`, which `dispatch results` prints), the checks read (`GET /api/v2/issues/{key}/checks`), the merge bot's gate ([The merge bot](/legion/dispatch/merge-bot/), "Where the bot's CI evidence comes from") and the check states settler each derive a target check at each head this way (`targetCheckCI`).
The check's `ci` names the target, its case, the execution kinds of the records used (`executed`, `reused-local` or `reused-remote`), the job that reported the deciding result, with its run, attempt and check run, and the target reports used as evidence.
A pass or a fail at a head is a derived result whose ID is `ci-run:target:<check run ID>:<document>:<block>:<repository>:<head>`, whose actor is the GitHub App `github-actions`, and whose time is when the deciding report was stored.

Before the first merge from a staging run, the merge bot reads the selection and results for that staging commit, run attempt, pull request number, and head.
Only a target in that selection's reached set is due from the staging run.
If a reached check fails or has no result, the bot posts no `merge-bot` success for that staging and merges none of its members from it.
The failing head leaves with the name of its check, and the remaining members can stage again.

A target the pull request's run did not select is not due at that head: the check's `pass_stands` reads `yes` there with no result, and the merge group's run decides it.
`dispatch results` prints that check as `- <id> (before_merge): not due at <sha>: the pull request's run did not select Bazel target <label>; the merge group's run decides it.`, and the Verification tab and the issue page show it as `Not due at this head`, never as a pass.

The settler stores the state of a target check at each head with its `ci_case`, and publishes a `check.state_changed` each time that state changes ([How Dispatch's events arrive](/legion/dispatch/envoy/#how-dispatchs-events-arrive)):

| `ci_case` | `state` | `reason` | CI's reports of the target at the head |
| --- | --- | --- | --- |
| `target_pass` | `yes` | empty | passed |
| `target_fail` | `no` | `fail` | failed |
| `target_no_result` | `no` | `no_result` | give no result |
| `target_not_selected` | `yes` | empty | name the target as one the pull request's run did not select |

A read of the reports that fails gives the check the case `read_failed` at that head, and the settler settles the issue again.

## Rolling out

The Legion daemon's intake terminates a `check.state_changed` whose `ci_case` it does not know, so a daemon release that knows the four target cases deploys before a Dispatch release that publishes them.
A build before the report tables neither reads nor writes them, so a rollback is the image alone, and the tables keep every report and overflow mark.
