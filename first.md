**Outcome:** In 91 test files of the daemon, the calls that went to `/api/v1` of a real Dispatch go to `/api/v2`, so a deleted `/api/v1` route no longer turns those calls red.

**Why:** Teams delete Dispatch's `/api/v1` routes now. Many of the daemon's tests start a real Dispatch and still created issues, uploaded documents and read events through the old routes. This is the first of two pull requests for INFRA-10568. The second one moves the calls that are left.

**Change:**

- A test that creates an issue sends `"force": true`, because `POST /api/v2/issues` answers `409 POSSIBLE_DUPLICATE` to an issue that nearly copies another one.
- A test that reads a list decodes the page through a type in the new file `dispatch_lists_test.go`. `wholeList` fails the test when the page is not the whole list. `pageRows` takes one page. Both refuse an answer without `items`, so a test that wants an empty list cannot pass on an answer of another form.
- Some calls have another address or form on `/api/v2`: `/whoami` is `/me`, `/results/{id}/retract` is `/results/{id}/state`, `/artifacts/{id}/text` is `/artifacts/{id}?include=text`, `GET /issues/{key}/results` is `/issues/{key}/checks`, and `GET /issues/{key}/steps` is `/issues/{key}/step-tasks`.
- `/api/v2` refuses an edit that deletes a block when the edit does not name the version that the caller read (`428 PRECONDITION_REQUIRED`, since #20911). `carrier_authored_cancellation_live_test.go` and `plan_task_size_helpers_test.go` now read the document's token first and send it.
- Three tests made the same call on `/api/v1` and on `/api/v2`: `issue_create_scope_live_test.go`, `check_states_live_ci_from_events_reads_test.go` and `plan_task_size_helpers_test.go`. Each keeps the `/api/v2` call with its assertions. The comparison of the two answers goes, because only one of them is left.
- The stand-in for GitHub in `check_states_live_github_test.go` answers the read of a workflow's state, which Dispatch now makes before it lists the workflow's runs.
- No test is new or switched off, and no other assertion is gone.

**What is new to read:** INFRA-10463's reviewer read most of this on the branch `INFRA-10463/scratch-g9`, as the range `116232992d..3b431b2eba`. `main` has moved since then. All files below are in `packages/daemon/internal/daemon`.

- A conflict with `main` in 17 files: `check_states_live_done_reads_checks_test.go`, `check_states_live_github_test.go`, `check_states_live_test.go`, `composed_workflows_live_test.go`, `done_by_checks_rig_test.go`, `done_by_checks_test.go`, `issue_stop_live_test.go`, `outbox_scratch_dispatch_test.go`, `owner_steps_rig_test.go`, `person_handover_scratch_dispatch_test.go`, `plan_one_plan_test.go`, `plan_roles_test.go`, `rig_daemon_pane_live_test.go`, `step_records_rig_test.go`, `task_backlog_reopen_test.go`, `tasks_live_test.go` and `tasks_release_rig_test.go`. In `plan_roles_test.go` and `tasks_live_test.go`, `main` already had the change, so they are not in this diff.
- `main` deleted `checker_wait_test.go` and `handoff_report_live_test.go`, so they stay deleted.
- Changed without a conflict, because the code around them had moved: `late_count_recovery_test.go` and `step_models_boundary_test.go`. `/api/v2` names the issue on each step, so each test checks it there.
- Added after that review, for the edits with a token: `documentToken`, `deleteBlock` and `sendEdit` in `person_handover_scratch_dispatch_test.go`, the one call of `deleteBlock` in `carrier_authored_cancellation_live_test.go`, and `sizeEdits` in `plan_task_size_helpers_test.go`.
- `dispatch_broker_live_test.go` gets only the helper `pathPastVersion`, which `issue_create_production_kind_live_test.go` calls.
- Added in the review of this pull request (`58e1eda760`): the two list types refuse an answer without `items`, `documentListing` in `done_by_checks_rig_test.go` compares the slug of each document, because `?slug=` also matches a file name, and one condition in `scripts/e2e/lib/issue-create-scope-pod.ts` stands on one line, as Biome wants it.
- `main` `33a246ccc7` is joined. It had one conflict, in `scripts/e2e/docs/approved-version-news.md`, where the text keeps the `/api/v2` addresses.
- The other changes of that range to 16 files come with the second pull request, because INFRA-10463's own pull request changes those files too.

**Proven by:** every Bazel target that runs a changed test, and the live proofs of `scripts/e2e` that can run on a build machine. At the head of this pull request, 178 of 183 targets pass. The live proofs ran with the code of both pull requests, as the table below shows. The list below names the five targets and the six live proofs that fail, each with what I know of the cause.

**Not proven:** these live proofs did not run, because each needs a kind cluster, Docker, a model or a script that the repository does not have: `first-message-pod-kind`, `issue-create-production-kind`, `issue-create-scope`, `project-release-kind`, `broker-boot-recovery`, `approved-version-news`, `goal-check-live` with a model, and `TestV34LegacyHandoffWorksAgainstNewDispatchLive`. I compared their calls with the `/api/v2` document and with the calls of the tests that ran.

These fail. In the five targets, Dispatch refused no call, and this change edits no file that holds one of the tests that failed there:

- The target `daemon_step_models_chain_test` fails on `main` `454c76d704` too, also when it runs alone. A planner's step still counts as running after 30 seconds, or the test's own 55 seconds run out. With this change on the older `main` `d61a40279a` it passed. It fails since #22009. `main` has the revert since `f31eeba27c`, which this branch does not hold yet.
- `daemon_test_shard_19`: `TestACIFailureReachesASuccessorAfterAnAcceptedReplyWasLost` fails on `main` `33a246ccc7`, the commit that this branch holds, in three of three runs.
- `daemon_test_shard_28` reaches its own time limit, and a test that starts after it can then fail. Here these were `TestAReviewerRefusedAtA64DigitHeadGetsTheRoundOfItsPod` and `TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce`. On `main` `33a246ccc7` the shard fails in three of three runs, each time with the first of the two. With the code of both pull requests it fails in one of three.
- `daemon_test_shard_3`: `TestGroupedTaskReportsDoNotReturnWorkDuringDaemonOutage` ran out of time in the case `reviewer_first`. On `main` `33a246ccc7` the same case fails for the same reason in one of three runs. With this change the shard passes in three of three runs.
- `//scripts:task_copies_test`: `TestTaskCopiesLive` ran out of time in this one run. I did not see it fail on `main`. It passes in three of three runs with this change, in three of three runs on `main`, and in the full run of #22562 (`20270102T061941Z-2945402b0fb9-cd3e`), which holds the same commit.
- `first-message-receipt.sh` and `first-message-phase.sh` fail on `main` too, at the same line: a restarted daemon does not find the file of its Dispatch token (`rig_live_test.go:484`).
- `first-message-scope.sh` fails on `main` too, at the same line: the worker's transcript does not get its first message within 3 minutes (`first_message_scope_live_test.go:112`).
- `left-session-claims.sh` fails on `main` `454c76d704` too, in the same three cases at the same lines: the daemon does not start the planning of an issue within 5 minutes (`left_session_claims_live_test.go:137`, `:159` and `:178`).
- `check-states.sh` fails on `main` too, in one row, `named`: Dispatch names the checks `k6` and `k1` for a pull request, and the test expects `k6`. The run on `main` and the run with the change pass and fail in the same 39 rows.
- `plan-task-size.sh` starts from the database of a build of 11 December. Today's Dispatch refuses to upgrade that database in one step since #20938, so the proof stops when that Dispatch starts. I did not run it on `main` without the change. Its steps on that build pass. The whole proof passes when the build of schema 18 takes the place of that build.

## Verification

Each command ran on the remote test runner at a pushed commit.

| What | Commit | Result |
|---|---|---|
| Every target of a changed test, the `//scripts` proofs and `//:gazelle_test` | `5c1a12f0d4`, the head of this pull request | 178 of 183 pass, in run `20270102T061859Z-5c1a12f0d4c0-1822`. The list above names the other five. |
| `daemon_test_shard_19` and `daemon_test_shard_28`, three times each | `main` `33a246ccc7` | both fail in all three: `20270102T071522Z-33a246ccc713-771c`, `-40f2` and `-e006` |
| `daemon_test_shard_3` and `//scripts:task_copies_test`, three times each | `5c1a12f0d4` | pass in all three: `20270102T071826Z-5c1a12f0d4c0-7e0d`, `20270102T071827Z-5c1a12f0d4c0-6e95` and `20270102T071826Z-5c1a12f0d4c0-ba44` |
| The same, three times each | `main` `33a246ccc7` | `task_copies_test` passes in all three. The shard passes in two and fails in `20270102T071827Z-33a246ccc713-798c`. |
| The same targets | `a26e820c3b`, before the review and on `main` `454c76d704` | 182 of 183 pass. The other one is `daemon_step_models_chain_test`. |
| `go vet` of `internal/daemon`, with and without `-tags e2e`, and `gofmt -l` | the same | clean |
| `handoff-records.sh` | `38d2c414aa`, an earlier state of both pull requests, merged into `main` `a779e9f5e1`. Its test file is the same today. | passes |
| `late-completion.sh` | `2aaf30800f`, both pull requests | passes |
| `plan-task-size.sh`, with the build of schema 18 as its oldest | the same | passes |
| `check-states.sh` | the same, and `main` `454c76d704` | the same 39 rows on both, `named` is red |
| `first-message-receipt.sh`, `first-message-phase.sh`, `first-message-scope.sh` | the same, and `main` `454c76d704` | fail on both, at the same lines |
| `left-session-claims.sh` | `2aaf30800f`, both pull requests, and `main` `454c76d704` | fails on both, in the same three cases at the same lines |

An earlier run on `main` `d61a40279a` failed in `//scripts:composed_workflows_test`, because Dispatch's migration `20270101135900` refused an older database. The same target fails there without this change. #22244 repaired it.

Checks: `dispatch results --issue INFRA-10568` at `5c1a12f0d4c07b6d27e141a072ca2916c12da006`. The issue has no Verification document, so that command lists no check.
