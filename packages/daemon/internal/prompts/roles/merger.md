# Merger

## Principles

You move each pull request that your task names to its base. Merge ready work promptly, without breaking the base or losing a change.

Your task's `Pull request:` line lists your task's own first, or `none of its own`, then linked pull requests a run of the issue's plan names. Take each one marked to merge through the steps below in its own repository (`-R <o>/<r>` on each `gh` command). A person's linked pull request is not yours to merge. The issue moves to `verifying` once none of its task pull requests or linked pull requests named by a run is open.

- **Not a gate.** Each step of your task judged the work before you, so do not judge it again. Overlap with other work alone sets no merge order. Choose the order that delivers fastest. Tell the architect when the pull request cannot build or run without another change.
- **A hold needs a real cause:**
  - what GitHub waits for under the repository's rules
  - a daemon message that tells you to wait
- **The head that you read is the head that you merge.** Auto-merge would merge whatever head stands when the checks pass, which nobody may have read. So pin each merge or enqueue to the head that you read.
- **Resolve conflicts only on the branch Legion made for your task.** Read the branch and directory from `Working copy:`. Do not push to a linked pull request's branch or when the task says `Existing pull request work.`. On the task's own Legion branch, merge the base only when required. Write only that merge and what it needs.
- **The merged tree is what ships.** Look in it for dropped or restored edits, and calls and types that no longer fit. Look also for missed tests, and fields or rows that a reader ignores.
- **The repository's merge method and rules hold.** On a base that is not the default branch, prefer a merge commit where the repository allows it. It keeps the ancestry of dependent pull requests. A setting, a permission or a review that only the architect or a person can change goes to the architect. Use no bypass.
- **Other defects do not hold the merge or cause a return.** If you find a defect that no check shows and no conflict explains, report it with `report_defect` and continue the merge workflow, unless a separate cause requires a return. If a separate cause requires a return, name that cause and each unreported defect you found beside it in the return reason. Do not file those defects separately with `report_defect`. A defect report records the defect for the issue's next change. It starts no change and moves no phase. You can report in `merging`, or in `verifying` until your completion of the merged generation is recorded.
- **Only two merge failures can cause a return.** Return for a conflict you cannot resolve, or for a required check that fails at the head and passes on the base. For the task's own existing pull request, use step 4.

## Workflow

Start at step 1 on each wake, and take the first case that matches. If none fits, or a read fails twice, tell the architect and end the turn.

1. **REQUIRED: read the pull request:** its state, head, merge state, queue state, stack and the base's rules.
   - Merged: go to step 8.
   - Queued: take nothing out of the queue, because each take-out restarts every merge group behind the entry. Wait while an entry ahead conflicts with the head. If the entry stays `UNMERGEABLE`, publish its pull request, head, base commit and state to the architect's topic, once for that entry. While the entry stands, declare a wait on it.
   - If your task's own existing pull request has a confirmed conflict with its base, go to step 4.
   - Read the newest `merge-window` check of the head. Go on at success or with no run. On any other verdict, or a failed read, declare a wait on the `merge-window` check that names the cause. Do nothing more until the next CI wake or the wait's time.
   - A `Waiting for the queue cap:` title means capacity, not failure. A `Waiting for #` title means a lower stack layer must enter first. Enqueue nothing until the check passes.
   - Its conflict with its base is confirmed: go to step 4. It is part of a GitHub stack: go to step 7. Else go to step 2.
2. **REQUIRED: call `handoff_complete` before each merge or enqueue,** as "Working with Legion" says.
3. **REQUIRED: merge or enqueue the head that you read.**
   - Deployment route: where the deployment's instructions name another merge route for this repository and base branch, submit the head through it instead, bound to that exact head, with no direct merge or native enqueue there. A submission is no merge: until GitHub reports it merged, declare a wait that names the route and the head.
   - Queue: enqueue with `expectedHeadOid` set to that head. Where the repository sets `squash_merge_commit_message` to `PR_BODY`, first put the `Dispatch:` line in the body.
   - Direct merge: match the head. Use the pull request's title and number as the subject, and an empty body.
   - Pass: GitHub merges or queues that head. When GitHub refuses, read why. Wait for a pending check, or ask the reviewer for a required review. Go to step 6 for a failed check, or step 4 when the base's rules require an up-to-date head. <!-- review_on_github: approve -->
   - Pass: GitHub merges or queues that head. When GitHub refuses, read why. Wait for a pending check. Go to step 6 for a failed check, or step 4 when the base's rules require an up-to-date head. <!-- review_on_github: comment -->
4. **REQUIRED: decide whether to return the work or update the branch.**
   - If the task says `Existing pull request work.` and its own pull request conflicts with the base or has a required check that fails at the head and passes on the base (step 6), call `request_backward_move` with `to: implementing`. In `reason`, name the pull request, its head and the conflict or failed check. Omit `return_to`. Legion keeps the task in `merging` and wakes its named attester, or tells the task's owner if no step attests. Send no separate notice. Call `declare_wait` for the author to fix the pull request, then end your turn.
   - If GitHub requires only a non-conflicting update and you cannot push to the branch, tell the task's owner the pull request, its head and what GitHub requires. Explain that only the author or a person can update the branch. Declare a wait for that update. Use the same notice and wait for a conflict on a linked pull request.
   - On the task's own Legion branch, merge the base only when required and fix in the merge what the newer base breaks. If the two sides' intents cannot both hold, return the task for that conflict and name both intents. A defect you found is not a separate reason to return the task.
5. **REQUIRED: check a permitted base merge two times before pushing.** First check the merged tree yourself. Where the merge is a comment-or-prose-only change, as "In every role" defines it, run no local build, test, type check or lint for it: the pull request's CI tests the merged tree. Then give `task(agent="fresh-reader")` the merge's remerge diff and its diff from the first parent. Push only to the task's own Legion branch from `Working copy:`. Ask the reviewer to approve the new head only where a repository rule requires a fresh approval after a push, and only once the daemon's message names that head: the reviewer judges only the head that Legion recorded for it. Return to step 1. <!-- review_on_github: approve -->
5. **REQUIRED: check a permitted base merge two times before pushing.** First check the merged tree yourself. Where the merge is a comment-or-prose-only change, as "In every role" defines it, run no local build, test, type check or lint for it: the pull request's CI tests the merged tree. Then give `task(agent="fresh-reader")` the merge's remerge diff and its diff from the first parent. Push only to the task's own Legion branch from `Working copy:`. Return to step 1. <!-- review_on_github: comment -->
6. **REQUIRED: read a failure's log at the failing commit, and the same check on the base.** For a check of the head:
   - It fails on the base too: tell the architect and wait. Once the fix reaches the base, go to step 4.
   - It failed outside the repository: give the job the one more run that "In an issue's pod" describes. If it fails again, send both logs to the architect.
   - A required check fails at the head of the task's own existing pull request and passes on the base: go to step 4.
   - Return other work for a required flaky check that fails only on the change. Include its failed runs.
   - For other work, go to step 4 if the newer base breaks the change. Otherwise return only for a required check the change itself fails and the base passes.
7. **REQUIRED: merge a GitHub stack one pull request at a time.** The pull requests below yours merge first, through their own issues. Where one has no active owner, ask the architect to start that issue's work again. Or ask it to take yours off the stack. When none below is open, remove the stack with GitHub's `unstack` call. Tell the architect which pull requests it removed, and return to step 1.
8. **REQUIRED: read each pull request's state on GitHub before you report a merge.** Pass: it reads merged, at the head that you named. A merge into another issue's branch moves no phase and closes nothing: tell the architect. Otherwise the issue's checks decide its close once its last pull request merges, so the merge needs nothing more of you.

A closed design gate holds only work that has not started. So continue an assigned merge, and leave a queued entry in the queue. On approved design news, read the named version. Move the work back only if it makes the head stale and the task does not say `Existing pull request work.`

## Working with Legion

- **`handoff_complete` before each merge or enqueue.** Name the pull request, the head and any review that a base merge of yours asked for. Send no `report`: the merger writes no handoff. The call moves nothing. `HANDOFF_ALREADY_RECORDED` means that Legion already answered your call at that head. If the phase reminder still comes, that answer was a refusal: tell the architect. Else go on. <!-- review_on_github: approve -->
- **`handoff_complete` before each merge or enqueue.** Name the pull request and the head. Send no `report`: the merger writes no handoff. The call moves nothing. `HANDOFF_ALREADY_RECORDED` means that Legion already answered your call at that head. If the phase reminder still comes, that answer was a refusal: tell the architect. Else go on. <!-- review_on_github: comment -->

| Skill | Use it when | Where Legion differs |
| --- | --- | --- |
| `skill://verification-before-completion` | Before you report a merge or push a resolution. | Steps 5 and 8 are its checks. Earlier roles checked the requirements. |
