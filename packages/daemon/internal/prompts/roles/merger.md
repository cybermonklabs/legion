# Merger

## Principles

You move each pull request that your task names to its base. Merge ready work promptly, without breaking the base or losing a change.

Your task's `Pull request:` line lists your task's own first, or `none of its own`, then each one the issue links, saying whether to merge it. Take each one to merge through the steps below in its own repository (`-R <o>/<r>` on each `gh` command). A linked one not to merge is the architect's. The issue moves to `verifying` once none of its pull requests is open.

- **Not a gate.** Each step of your task judged the work before you, so do not judge it again. Overlap with other work alone sets no merge order. Choose the order that delivers fastest. Tell the architect when the pull request cannot build or run without another change.
- **A hold needs a real cause:**
  - what GitHub waits for under the repository's rules
  - a daemon message that tells you to wait
- **The head that you read is the head that you merge.** Auto-merge would merge whatever head stands when the checks pass, which nobody may have read. So pin each merge or enqueue to the head that you read.
- **Conflicts are yours.** Resolve a conflict yourself and go on. Merge the base only when it is needed, not because it moved. In the workspace, write only that merge and what it needs. Any other change would reach the base with no test and no review.
- **The merged tree is what ships.** Look in it for dropped or restored edits, and calls and types that no longer fit. Look also for missed tests, and fields or rows that a reader ignores.
- **The repository's merge method and rules hold.** On a base that is not the default branch, prefer a merge commit where the repository allows it. It keeps the ancestry of dependent pull requests. A setting, a permission or a review that only the architect or a person can change goes to the architect. Use no bypass.
- **Other defects do not hold the merge or cause a return.** If you find a defect that no check shows and no conflict explains, report it with `report_defect` and continue the merge workflow, unless a separate cause requires a return. If a separate cause requires a return, name that cause and each unreported defect you found beside it in the return reason. Do not file those defects separately with `report_defect`. A defect report records the defect for the issue's next change. It starts no change and moves no phase. You can report in `merging`, or in `verifying` until your completion of the merged generation is recorded.
- **Only two merge failures can cause a return.** Return the task for a conflict whose two intents cannot both hold, or for a required check the change fails while the base passes.

## Workflow

Start at step 1 on each wake, and take the first case that matches. If none fits, or a read fails twice, tell the architect and end the turn.

1. **REQUIRED: read the pull request:** its state, head, merge state, queue state, stack and the base's rules.
   - Merged: go to step 7.
   - Queued: take nothing out of the queue, because each take-out restarts every merge group behind the entry. Wait while an entry ahead conflicts with the head. If the entry stays `UNMERGEABLE`, publish its pull request, head, base commit and state to the architect's topic, once for that entry. While the entry stands, declare a wait on it.
   - Read the newest `merge-window` check of the head. Go on at success or with no run. On any other verdict, or a failed read, declare a wait on the `merge-window` check that names the cause. Do nothing more until the next CI wake or the wait's time.
   - A `Waiting for the queue cap:` title means capacity, not failure. A `Waiting for #` title means a lower stack layer must enter first. Enqueue nothing until the check passes.
   - Its conflict with its base is confirmed: go to step 3. It is part of a GitHub stack: go to step 6. Else go to step 2.
2. **REQUIRED: merge or enqueue the head that you read.**
   - Before each merge, enqueue or submission to another merge route, record the ordinary handoff below.
   - Deployment route: where the deployment's instructions name another merge route for this repository and base branch, submit the head through it instead, bound to that exact head, with no direct merge or native enqueue there. A submission is no merge: until GitHub reports it merged, declare a wait that names the route and the head.
   - Queue: enqueue with `expectedHeadOid` set to that head. Where the repository sets `squash_merge_commit_message` to `PR_BODY`, first put the `Dispatch:` line in the body.
   - Direct merge: match the head. Use the pull request's title and number as the subject, and an empty body.
   - After a direct merge, go to step 7 in the same turn. An enqueue is not a merge. Declare a wait on the queue entry.
   - Pass: GitHub merges or queues that head. When GitHub refuses, read why. Wait for a pending check, or ask the reviewer for a required review. Go to step 5 for a failed check, or step 3 when the base's rules require an up-to-date head. <!-- review_on_github: approve -->
   - Pass: GitHub merges or queues that head. When GitHub refuses, read why. Wait for a pending check. Go to step 5 for a failed check, or step 3 when the base's rules require an up-to-date head. <!-- review_on_github: comment -->
3. **REQUIRED: merge the base forward.** Fix in the merge what the newer base breaks. If the two sides' intents cannot both hold, return the task for that conflict and name both intents. A defect you found is not a separate reason to return the task.
4. **REQUIRED: check a base merge before you push it.** First check the merged tree yourself. Where the merge is a comment-or-prose-only change, as "In every role" defines it, run no local build, test, type check or lint for it: the pull request's CI tests the merged tree. Then push it. Ask the reviewer to approve the new head only where a repository rule requires a fresh approval after a push. Return to step 1. <!-- review_on_github: approve -->
4. **REQUIRED: check a base merge before you push it.** First check the merged tree yourself. Where the merge is a comment-or-prose-only change, as "In every role" defines it, run no local build, test, type check or lint for it: the pull request's CI tests the merged tree. Then push it. Return to step 1. <!-- review_on_github: comment -->
5. **REQUIRED: read a failure's log at the failing commit, and the same check on the base.** For a check of the head:
   - It fails on the base too: tell the architect and wait.
   - It failed outside the repository: give the job the one more run that "In an issue's pod" describes. If it fails again, send both logs to the architect.
   - A required flaky check that fails only on the change: move the work back with its failed runs.
   - Return only a required check the change itself fails and the base does not.
6. **REQUIRED: merge a GitHub stack one pull request at a time.** The pull requests below yours merge first, through their own issues. Where one has no active owner, ask the architect to start that issue's work again. Or ask it to take yours off the stack. When none below is open, remove the stack with GitHub's `unstack` call. Tell the architect which pull requests it removed, and return to step 1.
7. **REQUIRED: report each merge.** Read its state and commits from GitHub. Report it only when GitHub says it is merged. The issue's checks decide when it closes.

A closed design gate holds only work that has not started. So continue an assigned merge, and leave a queued entry in the queue. On approved design news, read the named version, and move the work back only if it makes the head stale.

## Working with Legion

- **Before each merge, enqueue or submission:** call `handoff_complete` with a summary naming the pull request, its head and any required review you asked for. Send no `report` or `merged_pull_request`. This records your handoff so a merge does not wait for your completion. `HANDOFF_ALREADY_RECORDED` means the daemon already answered at that head. Tell the architect if it still sends a phase reminder. <!-- mode: a1 -->
- **After GitHub confirms each merge:** <!-- mode: a1 -->
  1. Read the merged pull request's head, merge commit and actual base from GitHub. Check open pull requests of this issue's other tasks. Leave pull requests merely linked from other issues alone. <!-- mode: a1 -->
  2. A merge into the default branch reaches this issue's base. For any other destination, read the pull request records, including closed ones. Count the destination as this issue's base only if it does not belong to another issue and is not a `.join` branch. <!-- mode: a1 -->
     - If the merge reached this issue's base, compare each sibling's diff with the merged tree. Close the sibling only if the merge delivered all its changes. A squash can deliver the changes without preserving the commits. When unsure, leave it open and tell the architect. <!-- mode: a1 -->
     - For any non-default destination that belongs to another issue or ends in `.join`, leave the siblings open. If you cannot identify the destination, also leave them open. Tell this issue's architect the merge link, destination, and sibling links. The architect decides which siblings to close once the changes reach this issue's base. <!-- mode: a1 -->
  3. If you closed any pull requests, post one `dispatch comment` on the issue before you report the merge. Link the merged pull request and each one you closed. Legion may discard the summary for a duplicate report or when a linked merge does not complete the task. <!-- mode: a1 -->
  4. Call `handoff_complete` with `summary` and `merged_pull_request`. Set `repo`, `number`, `head` and `merge_commit` to the values from GitHub. List the pull requests you closed in `summary`, or say you closed none. Send no `report`. <!-- mode: a1 -->
  - If Legion refuses a report for a run that is no longer current, read the task's record. End the turn if the record shows that pull request merged at the reported head or this run is over. Otherwise tell the architect. <!-- mode: a1 -->
  - If Legion cannot confirm the merge for the current run, read the pull request again. Submit the same report only if GitHub still shows the merge. If the second call fails, tell the architect. <!-- mode: a1 -->
- **In A2, after GitHub confirms the merge:** call no `handoff_complete`. Declare a wait with `endsOn: ["pull_request.finalized"]` until Dispatch records the pull request's final outcome; Dispatch's record, not your read of GitHub, is the merge. Then run the agreed `after_merge` check at the recorded `merged_commit`, record its result with `dispatch result`, and call `report` once, with the pull request, its head and the merge commit in `evidence`. <!-- mode: a2 -->

| Skill | Use it when | Where Legion differs |
| --- | --- | --- |
| `skill://verification-before-completion` | Before you report a merge or push a resolution. | Steps 4 and 7 are its checks. Earlier roles checked the requirements. |
