## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the pull request and the rules that GitHub applies to `main` on each wake and before each queue step.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read the rules with `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  If step 1 reads the pull request merged, go to step 8, then call `handoff_complete` with the merged head.
  If the rules read fails, or the rules require `merge-bot` alongside `ci` or a `merge_queue` rule, tell the architect with the read and end the turn.
  Read the head and its source with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,isCrossRepository`.
  When `isCrossRepository` is true, read the issue's comments, including any departure for this head whose `Reason:` says its head branch is in a fork.
  Post once on the issue that the fork pull request, named by number and head, waits for a merge route.
  Call the `legion` tool's `declare_wait` with `waiting_on` naming the pull request, head and missing merge route, and a `wake_at` to read the issue again.
  End the turn before any train submission, merge or enqueue.
  For a pull request from a branch of cybermonklabs/legion, take the first matching route below.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **While the rules lack `merge-bot` and either require `ci` or hold a `merge_queue` rule, read the train's Envoy role.**
  Call `envoy_role_get` with `{"role":"_.infra-7964-train"}`.
  The answer names the role without its `_.`.
  A holder last seen within the hour, live or unresponsive, selects the train.
  The train tests groups of accepted pull requests and squash-merges their members.
  On a gone holder or a failed role read, tell the architect once with the read and end the turn.
  If the answer is `unclaimed` and a `merge_queue` rule stands, take the GitHub queue case below.
  After a rollback, `main` requires `ci` again, with no `merge_queue` rule, and the train leaves its Envoy role unclaimed.
  For those rules and an `unclaimed` answer, tell the architect once with the reads.
  End the turn after that notification, with no Legion tool call.
  When the train has a holder, take step 1's cases with this train route in place of steps 2 and 3.
  Once the issue's architect has accepted the head that you read, recorded in Dispatch as the issue's checks require, send the holder this line alone with `envoy_send`, once for each head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  If the read shows no acceptance for that head, ask the architect once to record it.
  After the line or request, call the `legion` tool's `declare_wait` once, with a `waiting_on` that names the train and the head and a `wake_at` at which to read the issue's comments again, and end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  Before it merges, the train can push its own merge of `main` onto the head that you sent, a commit whose first parent is that head and whose message starts `Merge main into`: that new head needs no new acceptance and no new line, and step 8 passes on it as on the head that you sent.
  After you send a head, push nothing to it, not even a merge of `main` for step 1's conflict case, until the train or a comment names a conflict or a failed check of it: the train merges each member as its group's run tested it, and takes out of the group a member whose head you move.
  Then take step 4 for a conflict or step 6 for a failed check, and send the new head once the architect accepts it.
  The run that the train names is the train's, so rerun none of its jobs.
  Where step 6 shows that the change is not the cause, tell the architect once, with the train's comment or message, then declare the wait above.

- **While the rules hold a rule of type `merge_queue`, `main` takes squash merges through GitHub's merge queue.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  GitHub refuses to enqueue a head whose required check has not passed, and step 3 says what to do then.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **From the cutover, `main` requires `merge-bot` and `ci` is optional. Wait for Dispatch's merge bot.**
  The train ends and its Envoy claim is released at the cutover.
  Take this case regardless of any train claim.
  Dispatch's bot tests ready pull requests from branches of the repository and merges the members of each group that passes.
  Dispatch decides the verdict of the pull request's own `ci` at the current head.
  A pass or a verified stop at the `Build and test` limit with no earlier build or test failure satisfies that fact.
  A failed optional `ci` does not trigger step 6.
  On each wake, once step 1 has read the pull request, read the head's required checks and reviews and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  A failure of a check that `main` still requires, other than `merge-bot`, goes to step 6.
  A missing required review goes to the reviewer, or to the architect where only a person can give it.
  For a staging departure, use a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  A departure of this head with `Reason: the failed test reads a file that this pull request changes`, with a `Reason:` that starts `its staging held only it`, or with the line `This unit is held until a new head.` goes to step 6, with the run that the comment names.
  The run that a departure names is a staging run, the bot's: rerun none of its jobs.
  Where step 6 shows that the change is not the cause, tell the architect once, with the comment, then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: it conflicts with main` goes to step 4 once `git merge-tree` of the head onto `main`'s tip shows the conflict; if it shows none and no staging still holds the pull requests before it, tell the architect once, with the comment, and again only if a comment names a different cause or a new head.
  A departure of this head with `Reason: this stacked pull request does not include its current lower layer` gets a merge of that layer, its base, into it, as step 4 says.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  After each case above that did not move the work back, the cases that told the architect or the reviewer among them, and when no departure names this head, take step 1's cases with this in place of steps 2 and 3: call the `legion` tool's `declare_wait` once, with a `waiting_on` that names Dispatch's merge bot and the head and a `wake_at` at which to read the comments again, and end the turn.
  The wait ends with the merge, not with a run of the `merge-bot` check: the end of each declared wait, at its `wake_at` or sooner at news, is the wake that reads the comments again, and while the pull request is not merged, declare a new one.

- **If none of the routes matches, tell the architect once with the reads and end the turn.**

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
