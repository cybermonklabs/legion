## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge-only hold from the train, `merge-window`, `merge-bot` or Dispatch verification | Wait on the merge route and head. Continue testing and review. A hold alone starts no retry or return. |
| A required CI job fails, a merge group fails, or the train reports a failed check | Follow “Diagnosis” in the merger prompt and the route’s instructions below. |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read GitHub's rules for `main` before choosing the first matching route:** `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  If the read fails or GitHub requires both `merge_queue` and `merge-bot`, tell the architect what the read showed.
  Do not enqueue or merge in either case.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **While the Envoy role `_.infra-7964-train` is claimed and the rules do not require `merge-bot`, send accepted heads to the train.**
  The train uses no GitHub merge queue: it stages each group on a `refs/train/check/*` ref.
  The gate tests that exact commit, and the owner's proxy squash-merges each member on the passing receipt.
  Do not enqueue or merge a member yourself.
  When the rules do not require `merge-bot`, read the holder with `envoy_role_get` and `{"role":"_.infra-7964-train"}`.
  An answer that names a holder last seen within the hour, live or unresponsive, means this case, and the answer `no holder for role infra-7964-train` with the reason `unclaimed` means the next case.
  On a gone holder (last seen over an hour ago), or on any other failed read, take no queue step and tell the architect once, with the read.
  Where you would merge or enqueue the head, submit it to the train instead.
  Once the issue's architect has accepted the pull request, recorded in Dispatch as the issue's checks require, send the holder this line alone with `envoy_send`, once for each head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  After the line, call the `legion` tool's `declare_wait` once, with a `waiting_on` that names the train and the head and a `wake_at` at which to read the issue's comments again, and end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  A train base merge whose first parent is the submitted head and whose message starts `Merge main into` needs no new acceptance or submission.
  After you send a head, push nothing to it, not even a merge of `main` for a conflict, until the train or a comment names a conflict or a failed check of it: the train merges each member as its group's run tested it, and takes out of the group a member whose head you move.
  For a named conflict, merge into the head whichever base conflicts with it, `main` or the stack's lower layer, and resolve the conflict yourself; for a named failed check, follow “Diagnosis” in the merger prompt.
  Send the new head if you had to change it.
  Rerun none of the train's jobs.
  If the change did not cause the failure, tell the architect once with the train's evidence, then declare the wait above.
  When GitHub reports the pull request merged, follow “After GitHub confirms each merge” in the merger prompt.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  GitHub refuses to enqueue a head whose required check has not passed: wait for a pending check, and follow “Diagnosis” in the merger prompt for a failed one.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **While the rules require the check `merge-bot` (a `required_status_checks` rule that names the context `merge-bot`), Dispatch's merge bot merges every pull request whose trunk is `main`: take no queue step and merge nothing into `main`.**
  The bot tests ready pull requests in groups and merges each pull request of a passed group itself.
  On each wake, read the pull request; while it is not merged, read the head's required checks and reviews and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  The bot takes no head whose required check other than `merge-bot` failed or whose required review is missing, and no head that left one of its stagings for its own cause; it writes each departure on the issue in a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  A failed required check other than `merge-bot` goes to “Diagnosis”, and a missing required review goes to the reviewer, or to the architect where only a person can give it.
  A departure of this head with `Reason: the failed test reads a file that this pull request changes`, with a `Reason:` that starts `its staging held only it`, or with the line `This unit is held until a new head.` goes to “Diagnosis”, with the run that the comment names.
  The run that a departure names is a staging run, the bot's: rerun none of its jobs.
  Where “Diagnosis” shows that the change is not the cause, tell the architect once, with the comment, then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: it conflicts with main` gets a merge of `main` that you resolve yourself, once `git merge-tree` of the head onto `main`'s tip shows the conflict; if it shows none and no staging still holds the pull requests before it, tell the architect once, with the comment, and again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: this stacked pull request does not include its current lower layer` gets a merge of that layer, its base, into it, resolved the same way.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  After each case above that did not move the work back, the cases that told the architect or the reviewer among them, and when no departure names this head, do not merge or enqueue: call the `legion` tool's `declare_wait` once, with a `waiting_on` that names Dispatch's merge bot and the head and a `wake_at` at which to read the comments again, and end the turn.
  When the pull request is merged, follow “After GitHub confirms each merge” in the merger prompt.
  The wait ends with the merge, not with a run of the `merge-bot` check: the end of each declared wait, at its `wake_at` or sooner at news, is the wake that reads the comments again, and while the pull request is not merged, declare a new one.

- **No route applies.** Tell the architect what the rules and train role showed.
  Do not enqueue or merge.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
