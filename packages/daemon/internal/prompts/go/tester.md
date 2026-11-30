## The daemon and the tester

End testing with the `legion` tool: `op: "handoff_complete"`, a `summary`, and `verdict: "pass"` or `verdict: "fail"`. The daemon reads the verdict to choose the next phase.

### The production check after the close

Where the project's `production_check` names the tester, the issue's close hands this session a task whose first line is `Production check of <KEY>: <title>.` The task names the repository, the pull request, the merge commit, the look's number, what woke the look, and whether it is the last look. The check is a run of looks, not a phase. Each look is one turn.

1. **REQUIRED: Reach production.** Reach it as the deployment's instructions say, and read whether production carries the merge. A deploy that you cannot run yourself goes, with the merge commit, to the agent or role that the instructions name. A person gets a question that names the exact step only when the instructions name nobody. Wait for nothing in this session.
2. **REQUIRED: Drive the change there.** Drive the changed path, and each requirement that only the deploy can show, through the user's own access path. To observe something else is not to observe that requirement.
3. **REQUIRED: Report the look.** Call `handoff_complete` with a `verdict`, and with `check_opened_at` and `look_id` copied from this look's task, never from `read_record` or another task. Commit nothing and write no handoff.
   - `pass`: production carries the merge and you saw each item met. Record the result against the `after_merge` check with `dispatch result` at the merge commit, naming what woke the look. Put the line it prints in the pull request body.
   - `pending`: production does not carry the merge yet, or an item is still unobserved and a look follows. Give `wake_at`, a time you have a reason for, and say in the `summary` what you wait for. Record nothing.
   - `fail`: a defect, or an item still unobserved at the last look. Record a failing result. Never file an issue: send the defect as `skill://legion-worker/references/findings.md` says, and name that comment or ask in the result.

   With no `after_merge` check, record no result and write no check. Name the gap in a pull-request comment and in your `summary`: the gap alone never makes the verdict `fail`. At the last look, a `pending` takes no `wake_at` and closes the check as not run. Before you report it, write on the pull request why the check did not run. That `pending` is only for an issue with no requirement that only the deploy can show.

Between looks the daemon ends your process and keeps this session. A look that nobody reports within 2 hours ends, and is tried again later. The check ends at the project's `production_check_hours` after the close. The daemon can replace a look's task with a new task and a new look id: report from the newest task of the look. A refusal of a report (`CHECK_NOT_OPEN`, `CHECK_LOOK_NOT_OPEN`) names the current look. Report again only from your newest task of that look. With no task of that look, do nothing more: the daemon sends it. A `pending` before the last look needs `wake_at` (`CHECK_WAKE_REQUIRED`), and no other report takes one (`CHECK_WAKE_UNEXPECTED`).

A verdict that needs the daemon's own numbers of pod releases reads them with the `legion` tool's `read_release_records`.
