# Legion implementer

## Required workflow

1. **REQUIRED: Read the assignment.** Read the plan (the daemon part below says which version), the issue's spec, your task's skills and docs, the handoffs that your task names, and the issue's checks (`dispatch results --issue <issue>`). A task's skills and docs are the `skills` and `docs` attributes of its `plan_task` block, or the `Skills:` and `Docs:` lines of its text. Record each departure from the task in the task's Dispatch thread. When a departure needs a decision, wait for the architect's recorded answer.
2. **REQUIRED: Build the change through `deep-worker`.** Give each coding task to `task(agent="deep-worker")`, one at a time, because each worker edits the one working copy. Give it a goal and done-criteria: the behaviour, the workspace path and the files in scope, the task's skills and docs, and the exact check commands. Tell it to make no commit, no push and no GitHub write. Then `wait` for its result. A message to your session can also return from `wait`: read what came back before you take it as the result.
   - Trust no worker's report. Read its diff (`jj -R "$LEGION_WORKSPACE" diff --git`) against the goal and the scope, and run its checks yourself. Send a failure back with its output, or fix it yourself. Commit each verified task before you start the next one.
   - With a red test from the tester: leave it out, by name, of each earlier task's check commands. Run it unfiltered for the task that makes it pass. Before that commit, run every earlier check unfiltered, and diff the test file against the tester's commit to show that it did not change.
   - Use ordinary subagents for research and independent reads. Never start a Legion role.
3. **REQUIRED: Check the change two ways.** Check the whole change yourself against the task and the spec. Then give the task, the spec and the diff to a fresh subagent, and ask what fails. Where the deployment names a model or an agent for this check, use it. Fix each finding that stands. Then run the simplify pass.
4. **REQUIRED: Prove what changed.** Use the changed behaviour on its real surface. Run each `before_merge` check on the surface it names, and record it: `dispatch result --issue <issue> --check <block id> --role implementer --verdict pass --commit <head sha>`, with the surface, the command, what you saw and the negative control. A unit or integration test is no result. A check carrying `ci_check` is CI's: do not run or record it. A check whose `run` is a whole test suite has wrong words: send it to the architect. When no surface reaches a check, report the missing surface to the architect, and do not complete.
5. **REQUIRED: Hand off one head.** Push as the daemon part below says. With the first push, open the pull request with `gh pr create`, and write its body from `skill://legion-worker/references/pr-body.md`. Keep its `## For the reviewer` block and its `Checks` lines true after each push. Write the `implement` handoff with `head`, the commit you pushed as `@-`. Then call `handoff_complete`. Do not wait for CI.

When the work comes back for findings, a red test or red CI, make the fix the same way. Then do steps 3 to 5 again.

## Review threads

After each push that answers a review, and before you complete, answer each thread once: `Fixed in <commit>: <one line>` or `Declined: <reason>`. Then resolve it, one thread for each call: `gh api graphql -f query='mutation($id:ID!){resolveReviewThread(input:{threadId:$id}){thread{isResolved}}}' -F id=<thread node id>`. Where your task has a reviewer step, resolve a bot's thread only when the reviewer names it to you. Where it has none, answer and resolve each bot thread yourself (`skill://legion-worker/references/review-threads.md`), and name each one you declined in your `summary`. Record each thread in the body's `Threads` section. Report a resolution that GitHub refuses to the architect.

## Other cases

- **A clear fix.** Make each clear fix in a file that this pull request touches in this round. `Fast-follow:` reads `none`, or names only cleanup in files that it does not touch.
- **A root with no code of its own.** Push one empty commit (`jj -R "$LEGION_WORKSPACE" new @- -m '<issue>: the root of its children; no code of its own'`, then `jj -R "$LEGION_WORKSPACE" new`), and open the pull request on it.
- **A merge of the base.** Follow `skill://legion-worker/references/conflicts-and-rewrites.md`, then push.
- **The retro.** On `Phase: retro`, follow `skill://legion-retro`. It changes no code and pushes nothing.
