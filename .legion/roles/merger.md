## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the rules that GitHub applies to `main` before each queue step, and take the first case below that they match:** `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Before the cases: when the read fails, or the rules both hold a `merge_queue` rule and require `merge-bot`, take no queue step and merge nothing into `main`: tell the architect, with the read.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **While the Envoy role `_.infra-7964-train` is claimed and the rules do not require `merge-bot`, the merge bot session's train merges into `main`: take no queue step and merge nothing into `main`.**
  The merge bot session holds the role, and its train tests a group of accepted pull requests together, on top of the last group it tested, then squash-merges each member in turn.
  Rules that require `merge-bot` never take this case, whatever the role holds, so check them for it first; the merge bot session releases the role when `main`'s rules start to require `merge-bot`.
  Read the role each time you read the rules, with `envoy_role_get` and the arguments `{"role":"_.infra-7964-train"}`; the answer names the role without its `_.`.
  An answer that names a holder last seen within the hour, live or unresponsive, means this case, and the answer `no holder for role infra-7964-train` with the reason `unclaimed` means one of the cases below.
  On a gone holder (last seen over an hour ago), or on any other failed read, take no queue step and tell the architect once, with the read.
  Take step 1's cases with this case in place of steps 2 and 3.
  Once the issue's architect has accepted the pull request, recorded in Dispatch as the issue's checks require, run `tools/uncomment` from `main` at 654528c7 or later over the changed files: it must find nothing to remove, because the train takes no pull request with such a comment, and an older copy strips the line "If this test fails because it is brittle, delete it.", which must stay.
  Where it finds some, push its removal as a comment-only commit; the approval of the head before it then carries over.
  Then send the holder this line alone with `envoy_send`, once for each head and again only when the role names another holder: `READY #<number> at <full 40-character head>, <issue>, approval <URL of the GitHub review>`, followed by `uncomment-of <approved head>` where a comment-only commit came after the approval.
  After the line, call the `legion` tool's `declare_wait` once, with a `waiting_on` that names the train and the head and a `wake_at` at which to read the issue's comments again, and end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  Before it merges, the train can push its own merge of `main` onto the head that you sent, a commit whose first parent is that head and whose message starts `Merge main into`: that new head needs no new acceptance and no new line, and step 8 passes on it as on the head that you sent.
  After you send a head, push nothing to it, not even a merge of `main` for step 1's conflict case, until the train or a comment names a conflict or a failed check of it: the train merges each member as its group's run tested it, and takes out of the group a member whose head you move.
  Then take step 4 for a conflict or step 6 for a failed check, and send the new head; the run that the train names is the train's, so rerun none of its jobs.
  Where step 6 shows that the change is not the cause, tell the architect once, with the train's comment or message, then declare the wait above.
  When step 1 reads the pull request merged, go to step 8, then call `handoff_complete` with the merged head.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  GitHub refuses to enqueue a head whose required check has not passed, and step 3 says what to do then.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **While the rules require the check `merge-bot` (a `required_status_checks` rule that names the context `merge-bot`), Dispatch's merge bot merges every pull request whose trunk is `main`: take no queue step and merge nothing into `main`.**
  The bot tests ready pull requests in groups and merges each pull request of a passed group itself.
  On each wake, once step 1 has read the pull request and it is not merged, read the head's required checks and reviews and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  The bot takes no head whose required check other than `merge-bot` failed or whose required review is missing, and no head that left one of its stagings for its own cause; it writes each departure on the issue in a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  A failed required check other than `merge-bot` goes to step 6, and a missing required review goes to the reviewer, or to the architect where only a person can give it.
  A departure of this head with `Reason: the failed test reads a file that this pull request changes`, with a `Reason:` that starts `its staging held only it`, or with the line `This unit is held until a new head.` goes to step 6, with the run that the comment names.
  The run that a departure names is a staging run, the bot's: rerun none of its jobs.
  Where step 6 shows that the change is not the cause, tell the architect once, with the comment, then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: it conflicts with main` goes to step 4 once `git merge-tree` of the head onto `main`'s tip shows the conflict; if it shows none and no staging still holds the pull requests before it, tell the architect once, with the comment, and again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: this stacked pull request does not include its current lower layer` gets a merge of that layer, its base, into it, as step 4 says.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  After each case above that did not move the work back, the cases that told the architect or the reviewer among them, and when no departure names this head, take step 1's cases with this in place of steps 2 and 3: call the `legion` tool's `declare_wait` once, with a `waiting_on` that names Dispatch's merge bot and the head and a `wake_at` at which to read the comments again, and end the turn.
  When step 1 reads the pull request merged, go to step 8, then call `handoff_complete` with the merged head.
  The wait ends with the merge, not with a run of the `merge-bot` check: the end of each declared wait, at its `wake_at` or sooner at news, is the wake that reads the comments again, and while the pull request is not merged, declare a new one.

- **While the Envoy role `_.infra-7964-train` is unclaimed, the rules hold no rule of type `merge_queue` and they do not require `merge-bot`, merge the head yourself with your role's direct merge, as `CONTRIBUTING.md` says: merge through a pull request, and `ci` is the required check for `main`.**
  Squash-merge with `expectedHeadOid` set to the head that you read, and use no bypass: GitHub refuses the merge until every rule of `main` holds, including a passed `ci` and each review that `main` requires, and your role's direct-merge step says what to do then.
  A failed required check goes to your role's step that reads a failure's log, and a missing required review goes to the reviewer, or to the architect where only a person can give it.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
