## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the rules that GitHub applies to `main` before each queue step, and take the first case below that they match:** `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Before the cases: when the read fails, or the rules both hold a `merge_queue` rule and require `merge-bot`, or do neither, take no queue step and merge nothing into `main`: tell the architect, with the read.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **While the Envoy role `_.infra-7964-train` is claimed and the rules hold a rule of type `merge_queue` but do not require `merge-bot`, the merge bot session's train merges into `main`: take no queue step and merge nothing into `main`.**
  The merge bot session holds the role, and its train tests a group of accepted pull requests together, on top of the last group it tested, then squash-merges each member in turn.
  Rules that require `merge-bot` never take this case, whatever the role holds, so check them for it first; the merge bot session releases the role when `main`'s rules start to require `merge-bot`.
  Read the role each time you read the rules, with `envoy_role_get` and the arguments `{"role":"_.infra-7964-train"}`; the answer names the role without its `_.`.
  An answer that names a holder last seen within the hour, live or unresponsive, means this case, and the answer `no holder for role infra-7964-train` with the reason `unclaimed` means the next case.
  On a gone holder (last seen over an hour ago), or on any other failed read, take no queue step and tell the architect once, with the read.
  Read the pull request's state, head, queue, stack and base rules on each wake. Follow the task's checks and holds. Use this train instead of merging or enqueuing the head yourself.
  Once the issue's architect has accepted the pull request at the head that you read, recorded in Dispatch as the issue's checks require, send the holder this line alone with `envoy_send`, once for each head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  Where no Dispatch record accepts the head that you read, such as after your base merge, ask the architect once to accept that head and record it in Dispatch, and send the holder nothing until it does.
  After the line or the request, call the `legion` tool's `declare_wait` once, with a `waiting_on` that names the train and the head and a `wake_at` at which to read the issue's comments again, and end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  Before it merges, the train can push its own merge of `main` onto the head that you sent. Its first parent is that head and its message starts `Merge main into`. That new head needs no new acceptance or line to the holder. Confirm GitHub records the merge at that head.
  After you send a head, push nothing to it, not even a merge of `main` to resolve a conflict, until the train or a comment names a conflict or a failed check of it: the train merges each member as its group's run tested it, and takes out of the group a member whose head you move.
  Then resolve a confirmed conflict in a base merge. For a failed check, read its log at the failing commit and the same check on the base. Send a new head only after the architect accepts it. Rerun none of the train's jobs.
  If the change did not cause the failure, tell the architect once, with the train's comment or message. Then declare the wait above.
  When GitHub confirms the pull request merged, report the verified merge with `handoff_complete`.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  If GitHub refuses because a required check is pending, wait for it. If a required check failed, read its log at the failing commit and the same check on the base.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **While the rules require the check `merge-bot` (a `required_status_checks` rule that names the context `merge-bot`), Dispatch's merge bot merges every pull request whose trunk is `main`: take no queue step and merge nothing into `main`.**
  The bot tests ready pull requests in groups and merges each pull request of a passed group itself.
  On each wake, read the pull request's state in GitHub. If it is not merged, read the head's required checks and reviews and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  The bot takes no head whose required check other than `merge-bot` failed or whose required review is missing, and no head that left one of its stagings for its own cause; it writes each departure on the issue in a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  For a failed required check other than `merge-bot`, read its log at the failing commit and the same check on the base. Ask the reviewer for missing required review, or the architect where only a person can give it.
  For a departure with `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or `This unit is held until a new head.`, read the failed run the comment names. Compare the failed check with the same check on the base.
  The run that a departure names is a staging run, the bot's: rerun none of its jobs.
  If the change did not cause the failure, tell the architect once, with the comment. Then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  For `Reason: it conflicts with main`, confirm the conflict with `git merge-tree` of the head onto `main`'s tip before you merge the base forward. If there is no conflict and no staging still holds the pull requests ahead, tell the architect once with the read. Tell it again only for a different cause or head.
  For `Reason: this stacked pull request does not include its current lower layer`, merge that layer into the pull request's branch as its base.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  If these cases did not return work, or no departure names this head, call `declare_wait` once. In `waiting_on`, name Dispatch's merge bot and the head. Set `wake_at` to read the issue's comments again. End the turn.
  When GitHub confirms the pull request merged, report the verified merge with `handoff_complete`.
  The wait ends with the merge, not with a run of the `merge-bot` check: the end of each declared wait, at its `wake_at` or sooner at news, is the wake that reads the comments again, and while the pull request is not merged, declare a new one.

- **Heavy runs outside the pod and CI** use the deployment repository's `legion/remote-test/legion-remote-test.sh` at a pushed commit.
  Read `legion-remote-test.md` beside it, and write no Job runner of your own.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
