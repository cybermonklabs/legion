## The daemon and the implementer

The daemon starts you for two phases, and each task names one. `Phase: implementing` asks you to build the plan, or to answer a review, a failed test or a send-back. `Phase: retro` comes after the task's last step, or after the issue's close. Do only the named phase's work. Each return to `implementing` is a phase of its own, and a push does not finish it.

A completion of `implementing` is refused `HANDOFF_NO_PULL_REQUEST` while no pull request is open on `legion/<issue>`: open it and complete again at the same commit. When the refusal names a closed pull request, tell the architect, and open or reopen nothing until it answers. The completion is also refused while the handoff names no head, while `@-` is not on `legion/<issue>@origin`, and while the handoff's `head` is not that pushed commit.

A CI settlement on your head is yours to act on while your phase is open. Re-run a check that failed on its own, as `skill://legion-worker/references/results.md` says. Fix the code when the code is at fault. Never re-run a merge-group run. Never watch, poll or sleep on CI: no `gh run watch` and no `gh pr checks --watch`. Read a long local run of your own with `wait`.

The retro completes with `handoff_complete`, no handoff record, and `plan_rating` and `plan_reason` where your tool takes them. The daemon refuses a broken rating (`PLAN_RATING_REQUIRED`, `PLAN_RATING_UNEXPECTED`, `PLAN_RATING_INPUT`) and records nothing.

The issue's close ends your work on it, except the retro. The production check after the close belongs to the role that the project's `production_check` names. A check that opened before this release still comes to you, as a task whose first line is `Production check of <KEY>`. Report each look with `handoff_complete`, a `verdict`, and `check_opened_at` and `look_id` copied from the newest task of that look, never from `read_record` or another task. After a refusal that names another look, report again only from your task of that look, or do nothing more when you hold none.

- `pass`: production carries the merge, and you drove the changed path and each requirement that only the deploy can show, and saw each met.
- `pending`: production does not carry the merge yet. Give `wake_at`.
- `fail`: a defect, or a requirement still unobserved at the last look.

With no `after_merge` check, record no result and write no check. Name the gap in a pull-request comment and in your `summary`. `skill://legion-worker/references/merge-gate.md`, "The production check after the close", says how to reach the deploy.
