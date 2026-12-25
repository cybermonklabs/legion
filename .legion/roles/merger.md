## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge group or a required check that fails | `skill://systematic-debugging` |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the pull request and the rules that GitHub applies to `main` on each wake and before each queue step.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read the rules with `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  If GitHub says the pull request merged, follow "After GitHub confirms each merge" under "Working with Legion".
  If the rules read fails, or the rules require `merge-bot` alongside `ci` or a `merge_queue` rule, tell the architect with the read and end the turn.
  Select the active route before handling an open pull request, including one from a fork.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **Select the route from `main`'s rules and the train claim.**
  If `main` requires `merge-bot`, select Dispatch's bot.
  Otherwise, when `main` requires `ci` or has a `merge_queue` rule, call `envoy_role_get` with `{"role":"_.infra-7964-train"}`.
  Use the literal role name `_.infra-7964-train` for every pull request. It is shared across this repository and never uses the assigned issue key.
  The answer names the role without its `_.`.
  A holder last seen within the hour, live or unresponsive, selects the train.
  An `unclaimed` answer and a `merge_queue` rule select GitHub's queue.
  After rollback, `main` requires `ci` again with no `merge_queue` rule and the train leaves its Envoy role unclaimed.
  When `ci` is required, the queue is absent and the claim is `unclaimed`, tell the architect once with the reads and send your final response.
  This case ends the turn before the fork and wait instructions. Make no `legion` tool call, including `declare_wait`.
  On a gone holder or a failed role read, tell the architect once with the read and end the turn.
  If none of these routes matches, tell the architect once with the reads and end the turn.

- **If a route is active, read the head and its source with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,isCrossRepository`.**
  To declare a timed wait on an active route, read the current UTC time with `date -u` and set `wake_at` to an RFC 3339 time in the next 24 hours.
  When `isCrossRepository` is true, read the issue's comments, including any fork departure for this head.
  The bot's departure records its exclusion.
  Record the merger's wait on the issue with `dispatch comment --issue <issue> --body 'Fork pull request #<number> at <full head> waits for a merge route.'`
  Send that comment once per head, using the issue's comments to find any previous merger note for that head.
  Once the issue has the merger note, call the `legion` tool's `declare_wait` with `waiting_on` naming the pull request, head and missing merge route, and a `wake_at` to read the issue again.
  End the turn before any train submission, merge or enqueue.

- **When you select the train, submit the head through its holder.**
  The train tests groups of accepted pull requests and squash-merges their members.
  Follow the cases under "read the pull request", then use the train submission in place of a direct merge or enqueue.
  Once the issue's architect has accepted the exact head that you read, record the ordinary `handoff_complete` as "Working with Legion" says.
  Send the holder this line alone with `envoy_send`, once for each head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  If the handoff or send fails, tell the architect with the failure and end the turn.
  If the read shows no acceptance for that head, ask the architect once to record it.
  After Envoy accepts the submission or you ask for acceptance, call `declare_wait` once with a `waiting_on` that names the train and the head and a `wake_at` to read the issue's comments again.
  End the turn after declaring the wait.
  The train posts the merge commit on the issue when it merges the pull request.
  At the end of each wait, read the comments again and declare another wait while the pull request is open.
  The train can push its own merge of `main` onto the head that you sent, a commit whose first parent is that head and whose message starts `Merge main into`.
  That new head needs no new acceptance or submission.
  When GitHub confirms the merge, report the merged head that GitHub names, as "Working with Legion" says.
  After you send a head, leave it in place until the train or a comment names a conflict or a failed check.
  The train removes a member from its group if its head moves.
  For a conflict, follow "merge the base forward" and "check a base merge before you push it".
  For a failed check, follow "read a failure's log at the failing commit, and the same check on the base".
  The run that the train names is the train's.
  Leave its jobs as they ran.
  Send a new head once the architect accepts it.
  If the check evidence shows that the change did not cause the failure, tell the architect once with the train's comment or message, then declare the wait above.

- **When you select GitHub's queue, `main` takes squash merges through it.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  When GitHub refuses to enqueue, follow the refusal cases under "merge or enqueue the head that you read".
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again.

- **When you select Dispatch's merge bot, let it merge into `main`.**
  Use `handoff_complete` on this route only to report a confirmed merge.
  The train ends and its Envoy claim is released at cutover.
  Dispatch's bot tests ready pull requests from branches of the repository and merges the members of each group that passes.
  Dispatch decides the verdict of the pull request's own `ci` at the current head.
  A pass or a verified stop at the `Build and test` limit with no earlier build or test failure satisfies that fact.
  On each wake, read the head's required checks, reviews and the issue's comments (`dispatch read --ref dispatch://<issue>/comments`).
  A failed check that `main` still requires, apart from `merge-bot`, goes to "read a failure's log at the failing commit, and the same check on the base".
  When the optional `ci` check shows a failure, finish this checklist before reading staging departures or deciding to wait.

  1. Find the newest `ci.yaml` run started by a pull-request event at the current head. Read that run's latest attempt and its `ci` job, even when the first check read points at an older attempt of the same run.
  2. Check the latest job's status and conclusion. When the latest job completed with `success`, the earlier failure needs no new note. Continue with the bot route below. Continue this checklist only for a completed job with conclusion `failure`.
  3. Read that job's check-run annotations and `event.json` from the same run's `bazel-bep` artifact. Match the artifact's `pull_request`, `base_ref` and `head_sha` to this pull request. Confirm that the job and annotations come from the latest attempt and that the artifact is for this run and head and was created after that attempt began.
  4. Confirm that the selected run and its latest attempt are still current before reporting. If the run or attempt changed, start this checklist again with the latest result. If the records are missing or do not match, leave the verdict with Dispatch and continue with the bot route below.
  5. Look for the `failure` annotation `The action 'Build and test' has timed out after 20 minutes.` If the complete list lacks it, the matched job's failure requires the issue-note step below, even when the Bazel stream is unfinished and shows zero failed targets. If the annotation is present, check the job steps and Bazel events. Another failed step, a failed or aborted target, or a failed test before the limit also requires the note. Otherwise continue with the bot route below. Dispatch decides whether the timeout qualifies for admission.
  6. Post the required issue note with `dispatch comment`. Give the implementer the head, run link and failure evidence. If the issue already carries the note for this head and attempt, keep that note. Send your final response immediately. Make no `legion` tool call, including `declare_wait`.

  A missing required review goes to the reviewer, or to the architect where only a person can give it.
  For a staging departure, use a comment that starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  A departure of this head with `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or the line `This unit is held until a new head.` goes to the same failure workflow, with the staging run the comment names.
  The bot owns that run.
  Leave its jobs as they ran.
  If the check evidence shows that the change did not cause the failure, tell the architect once with the comment, then declare the wait below.
  A departure of this head with `Reason: it conflicts with main` goes to "merge the base forward" once `git merge-tree` of the head onto `main`'s tip shows the conflict.
  If it shows none and no staging still holds the pull requests before it, tell the architect once with the comment.
  Tell the architect again only if a comment names a different cause or a new head.
  For `Reason: this stacked pull request does not include its current lower layer`, apply "merge the base forward" using that layer as the base.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  Follow the cases under "read the pull request".
  If the work stays with the merger, use `declare_wait` in place of merging or enqueuing.
  Set `waiting_on` to Dispatch's merge bot and the head, with a `wake_at` to read the comments again.
  End the turn after declaring the wait.
  While the pull request is open, read the comments on each wake and declare a new wait.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
