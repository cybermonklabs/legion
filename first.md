**Outcome:** The old `/api/v1` addresses of Dispatch can go without a red daemon test in 97 of the daemon's test files: each of them now calls `/api/v2`.

**Why:** Eight teams delete `/api/v1` routes of Dispatch this week. The daemon's tests start a real Dispatch, and many of them still created issues, uploaded documents and read events on `/api/v1`, so each deletion would turn them red. This is the first of two pull requests for INFRA-10568. The second moves what is left.

**Change:**

- A test that creates an issue on `/api/v2` sends `"force": true`, because `/api/v2` answers `409 POSSIBLE_DUPLICATE` to an issue that nearly copies another.
- A test that reads a list decodes the `/api/v2` page through one of two types in the new file `dispatch_lists_test.go`: `wholeList` fails the test when the page is not the whole list, and `pageRows` takes one page.
- A few reads moved to another address because `/api/v2` has no address of the same name. For example, `/role-holders` is `/role-holder-set`, `/whoami` is `/me`, and `/schema/blocks` is `/block-schema`.
- No test is new, and no assertion is gone.

**Where to look:** INFRA-10463's reviewer has read these changes on the branch `INFRA-10463/scratch-g9`, over the range `116232992d..3b431b2eba`. `main` has moved since, so only the following files are new to read.

- These files had a conflict with `main`, all in `packages/daemon/internal/daemon`: `check_states_live_done_reads_checks_test.go`, `check_states_live_github_test.go`, `check_states_live_test.go`, `composed_workflows_live_test.go`, `done_by_checks_rig_test.go`, `done_by_checks_test.go`, `issue_stop_live_test.go`, `outbox_scratch_dispatch_test.go`, `owner_steps_rig_test.go`, `person_handover_scratch_dispatch_test.go`, `plan_one_plan_test.go`, `plan_roles_test.go`, `rig_daemon_pane_live_test.go`, `step_records_rig_test.go`, `task_backlog_reopen_test.go`, `tasks_live_test.go` and `tasks_release_rig_test.go`. `main` has deleted two more, `checker_wait_test.go` and `handoff_report_live_test.go`, so they stay deleted.
- These files changed without a conflict, because the code around them had moved: `late_count_recovery_test.go` and `step_models_boundary_test.go` now read the issue on each step, where `/api/v2` has it, and no longer once on the list.
- `dispatch_broker_live_test.go` gets one helper, `pathPastVersion`, which another file of this change calls.
- 15 files of that range come with the second pull request, as INFRA-10568's plan says: INFRA-10463's own pull request changes them too.

