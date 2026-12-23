## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

### Rules for `main`

For a pull request in `cybermonklabs/legion` whose trunk is `main`, read GitHub's rules for `main` before each queue step: `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`. The trunk is `main` when the base is `main` or the pull request is in a GitHub stack rooted at `main`.

The rules must hold exactly one of a `merge_queue` rule and a required `merge-bot` check. If the read fails, both apply, or neither applies, take no queue step and merge nothing into `main`. Tell the architect and include the read.

For another trunk, such as a task's join branch, or another repository, follow your role's regular steps regardless of Legion's `main` rules. For Legion's `main`, take the first matching case below.

### Envoy train

If the rules have `merge_queue` and do not require `merge-bot`, read the role with `envoy_role_get` and `{"role":"_.infra-7964-train"}`. Read it each time you read the rules. The answer names the role without its `_.`.

Rules that require `merge-bot` skip this case regardless of the role. The session releases the role when `main` starts requiring `merge-bot`.

- Use the train if a holder was last seen within the hour, whether live or unresponsive. Take no queue step and merge nothing into `main` yourself. The merge bot session holds the role. It tests a group of accepted pull requests on top of its last tested group, then squash-merges each member in turn.
- The answer `no holder for role infra-7964-train` with reason `unclaimed` leads to the GitHub queue case.
- If the holder is gone (last seen over an hour ago), or any other read fails, take no queue step. Tell the architect once with the read.

1. **Read the head.** On each wake, read the pull request's state, head, queue, stack and base rules. Follow the task's checks and holds.
2. **Send an accepted head.** When the issue's architect records acceptance in Dispatch for the head you read, as the issue's checks require, use `envoy_send`. Send the holder just this line: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`. Send it once per head. Send it again for that head only when the role names another holder.
   - If Dispatch does not record acceptance for that head, for example after your base merge, ask the architect once to accept it and record the acceptance. Send the holder nothing until the architect does.
3. **Declare the wait.** In `waiting_on`, name the train and head. Set `wake_at` to reread the issue's comments. After the line or request, call the `legion` tool's `declare_wait` once with those fields. End the turn.
4. **Confirm the merge.** The train posts the merge commit on the issue. At each end of the wait, reread the issue's comments for that commit.
   - Before it merges, the train can push its own merge of `main` onto the submitted head. Its first parent is that head and its message starts `Merge main into`. That new head needs no new acceptance or line to the holder. Confirm GitHub records the merge at that head.
   - When GitHub confirms the merge, report it with `handoff_complete`.
   - Declare a new wait while the pull request is not merged.

After you send a head, push nothing to it, not even a merge of `main`. Push again only after the train or a comment names a conflict or failed check for that head. The train merges the tested members and removes a member from the group if you move its head.

Resolve a confirmed conflict in a base merge. For a failed check, read its log at the failing commit and the same check on the base. Rerun none of the train's jobs. Send a new head only after the architect accepts it. If the change did not cause the failure, tell the architect once with the train's comment or message. Then declare the wait above.

### GitHub merge queue

When this case matches `merge_queue`, GitHub's merge queue squash-merges into `main`. The pull request title becomes the commit subject.

1. **Enqueue an approved pull request at the back.** Labels do not change its place. Never set `jump: true` on `enqueuePullRequest` or ask anyone to jump the queue.
2. **Read a refusal.** Wait if a required check is pending. If a required check failed, read its log at the failing commit and the same check on the base.
3. **Handle a queue removal.** The queue removes an entry that no longer merges onto the entries ahead of it. Merge `main` only if `git merge-tree` of the head onto the tip of `main` shows the conflict. Then queue it again.

### Dispatch merge bot

When a `required_status_checks` rule names the `merge-bot` context, Dispatch's merge bot merges every pull request whose trunk is `main`. Take no queue step and merge nothing into `main`. The bot tests ready pull requests in groups and merges each member of a passed group.

1. **Check GitHub on each wake.** If GitHub confirms the pull request merged, report the verified merge with `handoff_complete`. Otherwise read the head's required checks and reviews, and read the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
2. **Read failed checks and missing reviews.** The bot takes no head with a failed required check other than `merge-bot`, a missing required review or a departure caused by that head. For a failed required check other than `merge-bot`, read its log at the failing commit and the same check on the base. Ask the reviewer for a missing required review, or the architect when only a person can give it.
3. **Read a staging departure.** The bot records each one on the issue with a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and includes a `Reason:` line. A run it names is the bot's staging run. Rerun none of its jobs. Use the case that matches:
   - For `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or `This unit is held until a new head.`, read the failed run named in the comment. Compare the failed check with the same check on the base.
     If the change did not cause the failure, tell the architect once with the comment. Then declare the wait below. At each end of that wait, reread the comments. Tell the architect again only for a different cause or a new head.
   - For `Reason: it conflicts with main`, confirm with `git merge-tree` of the head onto the tip of `main` before merging the base. If there is no conflict and no staging still holds the pull requests ahead, tell the architect once with the read. Tell it again only for a different cause or a new head.
   - For `Reason: this stacked pull request does not include its current lower layer`, merge that layer into the pull request's branch as its base.
   - For any other `Reason:` without `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, let the bot test the same head again.
4. **Wait for the merge.** If these cases did not return work, or no departure names this head, name Dispatch's merge bot and the head in `waiting_on`. Set `wake_at` to reread the issue's comments. Call `declare_wait` once and end the turn.
   The wait ends with the merge, not with a run of the `merge-bot` check. Reread the comments at `wake_at` or when news wakes you sooner. Declare a new wait while the pull request is not merged.

### Other merge rules

- **Heavy runs outside the pod and CI.** Use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit. Read `legion-remote-test.md` beside it. Use that runner rather than writing a Job runner.
- **`bun.lock` after a merge of `main`.** If the merge touched `bun.lock`, take one side whole. Commit what `bun install` writes only if it contains just the lines the change explains. `lockfileVersion` must stay unchanged and each entry that names a registry must name npm's registry.
- **Structural moves.** Use `legion-carry` (`tools/moves/`) for a base merge across a structural move.
