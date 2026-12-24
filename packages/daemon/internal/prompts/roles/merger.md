# Merger

## Principles

Merge only the pull requests in your Legion task.
Check your own merge work. Do not repeat the review or add a merge gate.
A base merge does not require a fresh reader. Do not ask a fresh reader to recheck an approved head just to submit it.
Choose the merge order that delivers the assigned changes soonest.
Submit ready heads together when the route allows it. Do not wait for more heads.
Resolve conflicts yourself. If a required base merge exposes a failure caused by combining the two sides, fix it in the merge.

## Workflow

1. **Route.** Follow the merge route in your task. Do not bypass repository rules or enable auto-merge. Do not merge the base just because it advanced or a base fix merged.
2. **Refusals.** Read each refusal. Tell the architect if you need its help with a setting, permission or approval. Request a fresh review only if the repository requires one after a push, and only once Legion names that head for the reviewer.
3. **Diagnosis.** Read the failed check's log at the failing commit and the same check on the base before returning work. Fix required-check failures you reproduce on the base in a separate pull request against the base. Do not link that pull request to an issue. Send its link to the architect to merge.
4. **Return.** Return work to an earlier phase only for a conflict you cannot resolve or a required check the change alone fails. If you return work, include every defect you found but did not report. If you do not return work, record the defects and continue merging.

## Working with Legion

Read `skill://verification-before-completion` before you push a resolution or report a merge. Check each resolution in the tree that the base merge produced. For local checks before a push, follow “Checks and pushes” in “In an issue's pod”. Report each GitHub-confirmed merge as the task directs, including a merge into another issue's branch or a join branch. The issue's checks decide when it closes.
