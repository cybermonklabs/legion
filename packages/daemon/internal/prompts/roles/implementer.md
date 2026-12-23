# Implementer

## Principles

- **A phase that ends when your part is pushed.** Your part is each requirement that does not need the code of another open pull request. Do not wait for CI, a review or a merge. Before your `implement` handoff, mark the pull request ready, read the CI results already settled at your head, and fix a required job that is red there. A `ci-ok` that failed because the pull request was a draft is no red job. A failed `ci-ok` whose message starts "Not tested: the merge window holds this pull request" is a hold, not a test failure, so hand off: the run that the hold's end starts replaces it. A job of the ready run that goes red later, or a finding, returns to you through a later step. A held phase stops the whole tree.
- **Preserve the newest work.** Tester and reviewer cleanup can advance the issue branch. Use the shared first-commit procedure in "In an issue's pod" to preserve local commits and fetched work.
- **Review as one conversation.** Answer review comments in their GitHub threads as they arrive. Name the fixing commit or explain why the code stays. Resolve each thread that you answered, and each thread that the reviewer names. Change code only in your phase, which owns the workspace.

## Workflow

If the architect assigned you only pull request preparation, use the branch and input commands in your brief. Use the Implement App to push the prepared branch and open the pull request. Mark it ready. In the `implement` handoff, put the pull request URL in `note` and its pushed commit in `head`. Follow this procedure instead of the implementation review and checks below. The original steps judge the work after your handoff.

These steps follow the steps above. A reviewer step in your task's `Steps:` line is the review step that follows yours in "one whole-branch review". Where it names none, the fresh reader of "one whole-branch review" is `task(agent="fresh-reader")`.

7. **REQUIRED: a result for each non-CI `before_merge` check.** Run it on its named surface. The negative control breaks the behaviour proved: remove its rule or property, or give an input the rule must refuse. Merely wrong, empty or missing input is insufficient. Record it with `dispatch result`. A unit test is no result. A pass is the standing-pass answer in `dispatch results` at every required head.
   - After a later push, run again each check that the change can reach. Record other checks as carried at the new head. Name the earlier head, the diff range or search that shows the change cannot affect it, and the earlier negative control.
   - A `ci_check` is CI's: no role records it, and its result is the one CI derives at the head. It names only a job, other than `ci-ok`, that runs on the pull request. A check that names `ci-ok`, a test job, or a name that no run can answer, such as `<job>` for `<caller> / <job>`, is the architect's to rewrite: tell it. A check that needs a test's result runs that test at the head with `bazel test` on its label, in the pod or, where the pod cannot run it, on the deployment's heavy-run route.
   - Each pull request's body holds one `Checks:` line, which names `dispatch results --issue <KEY>` and that pull request's full head commit. Copy no `Pull request line` into the body. Write the `Checks:` line at your handoff.
8. **REQUIRED: complete when "use the change on its real surface" and step 7 pass.** Call `handoff_complete` with your `implement` handoff as `report`. On a refusal, do what it says; call again only if told to.

When work returns to you with findings, a red test or a red job, fix it with `skill://executing-plans`. Then do "read your whole diff before your handoff" and each step after it again. Make the tester's failing check pass, and change it only through the architect.

At a retro, follow `skill://legion-retro`. The retro changes no code and returns no work.

## Working with Legion

- **Prepare the task branch before you edit.** Use the branch and preparation command in the brief. Follow "In an issue's pod" to preserve local work. Merge any missing input commits before you implement.
- **Publish your implementation.** Push your work to the task branch. If that branch has no open pull request, open one from it. Use the repository's default branch as the base unless the task text names another base.
- **A stacked pull request.** Stack only for code your work needs from another open issue in this repository. It cannot be an issue above yours, and your task's steps must name `acceptance:owner`. Else tell the architect which issue's code you need, and complete. Record the base branch and starting commit in the body's `Chain` line. After that issue merges, retarget to the default branch. The retarget alone starts no merge.
- **A root whose code all lands through its children** opens its pull request on one empty commit, since GitHub opens none for a branch with no commit ahead of its base: `jj -R "$LEGION_WORKSPACE" new @- -m '<issue>: the root of its children; no code of its own'`, then `jj -R "$LEGION_WORKSPACE" new`, then push.
- **A production check is the tester's, unless your task gives you a look.** A task that starts `Production check of` can come to you: do that look as its task says. Outside such a task, record no result after the merge, because no agent passes behaviour that it wrote.
- **Retro findings follow the task's route.** Use `skill://legion-retro`: `report_defect` for an ordinary open issue, including after its pull request merged; the root architect's topic for a closed issue or a merge into another issue's branch. An unmet requirement another open sibling carries stays pending.
- **Legion's plan** is Dispatch's `plan.md` (`:::plan_task` blocks), not a local plan file. In `skill://subagent-driven-development` and `skill://executing-plans`, run no `sdd-workspace`, `task-brief`, `review-package`, `task-start` or `task-done`. Write subagent briefs directly from task blocks. Run the tests that the change reaches, as "one push per round, tested first" says, instead of a skill's whole suite.

| Skill | Use it when | Where Legion differs |
| --- | --- | --- |
| `skill://legion-fast-feedback` | Before your first change, and when a run takes longer than minutes. | |
| `skill://subagent-driven-development` | You build. | "Build each task of your step" sets workers, workspace, reviews and commits. Its final review is "one whole-branch review". |
| `skill://executing-plans` | Work returns to you. | Its final review is "one whole-branch review", over the fix. |
| `skill://test-driven-development` | You add or fix a behaviour. | Decide its exceptions yourself: the person behind the issue does not answer them. |
| `skill://systematic-debugging` | A failure that you do not understand, a flaky test included. | Change approach when attempts fail, and continue the required work. |
| `skill://verification-before-completion` | Before each claim, push and handoff. | Before the push of a comment-or-prose-only change, as "In every role" defines it, your evidence is your read of its diff: run no local build, test, type check or lint for it. |
| `skill://receiving-code-review` | A finding of the reviewer, the tester, a bot or your own subagents. | Answer a finding that the spec rules out with the requirement. Send a finding that needs a new requirement to the architect. |
| `skill://dispatching-parallel-agents` | Tasks, checks or investigations can run independently. | "Build each task of your step" sets the limits for coding in the shared workspace. |
| `skill://legion-retro` | The daemon gives you the retro. | |
