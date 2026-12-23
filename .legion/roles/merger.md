## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A GitHub merge group fails, or a required check fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

### Rules for `main`

For a pull request in `cybermonklabs/legion` with trunk `main`, read GitHub's rules for `main` before each queue step: `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
The trunk is `main` if the pull request targets `main` or belongs to a GitHub stack rooted at `main`.

The rules must include either a `merge_queue` rule or a required `merge-bot` check, not both. If neither applies, both apply, or the read fails, take no queue step and merge nothing into `main`. Send the architect the read.

For another trunk, such as a task's join branch, or another repository, follow your merge task and the regular role steps. For Legion's `main`, take the first matching case below.

### Envoy train

If the rules have `merge_queue` and do not require `merge-bot`, look up the train with `envoy_role_get` and `{"role":"_.infra-7964-train"}` each time you read the rules. The answer names the role without its `_.`.

Rules that require `merge-bot` skip this case regardless of the role. The merge bot session releases the role when `main` starts requiring `merge-bot`.

- Use the train if Envoy last saw a holder within the hour, whether live or `unresponsive`. Take no queue step and merge nothing into `main` yourself. The merge bot session holds the role. Its train tests groups of accepted pull requests on top of the last group it tested. It then squash-merges each member in turn.
- The answer `no holder for role infra-7964-train` with reason `unclaimed` leads to the GitHub queue case.
- If Envoy last saw the holder over an hour ago or the lookup fails, take no queue step. Send the architect the lookup result once.

1. **Read the head.** On each wake, read the pull request's state, head, queue status, stack and base rules. Follow the checks and holds specified in the task.
2. **Send an accepted head.** The issue's architect must record acceptance for the exact head in Dispatch, as the issue's checks require. Use `envoy_send` to send the holder just this line: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`. Send it once per head. Send it again for that head only when the role names another holder.
   - If Dispatch does not record acceptance for that head, for example after your base merge, ask the architect once to accept it and record the acceptance. Send the holder nothing until the architect does.
3. **Declare the wait.** After you send the line or request acceptance, call the `legion` tool's `declare_wait` once. Name the train and head in `waiting_on`. Set `wake_at` for the next read of the issue's comments. End the turn.
4. **Confirm the merge.** The train posts the merge commit on the issue. At each end of the wait, reread the issue's comments for that commit.
   - The train can merge `main` into the submitted head before it merges the pull request. The new commit's first parent is the submitted head and its message starts `Merge main into`. That new head needs no new acceptance or line to the holder. Confirm on GitHub that the pull request merged with that new commit as its head.
   - When GitHub confirms the merge, report it with `handoff_complete`.
   - Declare a new wait while the pull request is not merged.

After you send a head, push nothing to it, not even a merge of `main`. Push again only after the train or a comment names a conflict or failed check for that head. The train merges the tested members and removes a member from the group if you move its head.

Resolve a confirmed conflict by merging the base. For a failed check, read its log at the failing commit and the same check on the base. Rerun none of the train's jobs. Send a new head only after the architect accepts it.

If the change did not cause the failure, tell the architect once with the train's comment or message. Then declare the wait above.

### GitHub merge queue

With `merge_queue`, GitHub squash-merges into `main` through its queue. The pull request title becomes the commit subject.

1. **Enqueue an approved pull request at the back.** Labels do not change its place. Never set `jump: true` on `enqueuePullRequest` or ask anyone to jump the queue.
2. **Read a refusal.** If GitHub refuses because a required check is pending, wait for that check. If a required check failed, read its log at the failing commit and the same check on the base.
3. **Handle a queue removal.** The queue removes an entry that no longer merges onto the entries ahead of it. Merge `main` only if `git merge-tree` of the head onto the tip of `main` shows the conflict. Then queue it again.

### Dispatch merge bot

When a `required_status_checks` rule names the `merge-bot` context, Dispatch's merge bot merges every pull request whose trunk is `main`. Take no queue step and merge nothing into `main`. The bot tests ready pull requests in groups and merges each member of a passed group.

1. **Check GitHub on each wake.** If GitHub confirms the pull request merged, report it with `handoff_complete`. Otherwise read the head's required checks and reviews. Read the issue's comments with `dispatch read --ref dispatch://<issue>/comments`.
2. **Read failed checks and missing reviews.** The bot skips a head with a failed required check other than `merge-bot` or a missing required review. It also skips a head that caused its own staging removal. For a failed required check other than `merge-bot`, read its log at the failing commit and the same check on the base.
   - For a missing review on the issue's own pull request, ask its Legion reviewer.
   - For a side pull request that needs review, ask the architect to put the change in the issue's own pull request if it is open. If none is open, ask the architect to use `assign_review` for the side pull request if it is eligible.
3. **Read a staging departure.** Match the issue comment starting `#<number> at <first 12 characters of the head> left merge bot staging` to the pull request and head. It includes a `Reason:` line. Any run it names is the bot's staging run. Rerun none of its jobs. Use the case that matches:
   - Match `Reason: the failed test reads a file that this pull request changes`, a line starting `Reason: its staging held only it`, or `This unit is held until a new head.` Read the failed run named in the comment. Compare the failed check with the same check on the base.
     If the change did not cause the failure, tell the architect once with the comment. Then declare the wait below. On each wake from that wait, reread the comments. Tell the architect again only if a comment names a different cause or a new head.
   - For a line starting `Reason: it conflicts with main`, confirm with `git merge-tree` of the head onto the tip of `main` before merging the base. If there is no conflict and no staging still holds the pull requests ahead, tell the architect once and include the read. Tell the architect again only for a different cause or a new head.
   - For `Reason: this stacked pull request does not include its current lower layer`, merge the current lower branch in the stack into the pull request's branch.
   - For any other `Reason:` without `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, let the bot test the same head again.
4. **Wait for the merge.** If you returned work to an earlier phase, skip this wait. Otherwise name Dispatch's merge bot and the head in `waiting_on`. Set `wake_at` for the next read of the issue's comments. Call `declare_wait` once and end the turn.
   A run of the `merge-bot` check does not end the merge wait. Reread the comments at `wake_at` or when news wakes you sooner. Declare a new wait while the pull request is not merged.

### Other merge rules

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.
- **`bun.lock` after a merge of `main`.** If the merge touched `bun.lock`, start from either side's complete file. Compare the result of `bun install` with the side you chose. Commit it only if the pull request's change explains each difference, `lockfileVersion` stays unchanged and every named registry is npm's.
- **Structural moves.** Use `legion-carry` (`tools/moves/`) for a base merge across a structural move. See `tools/moves/README.md` for move maps.
