## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge-only hold from the train, `merge-window`, `merge-bot` or Dispatch verification | Wait on the merge route and head. Continue testing and review. A hold alone starts no retry or return. |
| A required CI job fails, a merge group fails, or the train reports a failed check | Follow “Diagnosis” in the merger prompt and the route’s instructions below. |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the pull request and the effective rules on each wake.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read the rules with `gh api --paginate repos/cybermonklabs/legion/rules/branches/main`.
  If GitHub reports the pull request merged, follow “After GitHub confirms each merge” under “Working with Legion”.
  If the rules read fails, tell the architect what the read showed and end the turn.
  Do the same if `main` both requires `merge-bot` and requires `ci`.
  Do the same if `main` both requires `merge-bot` and has a `merge_queue` rule.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **A base merge into an approved pull request, on every route below.**
  After you push a merge of `main` or of a stack's lower layer, read `reviewDecision` at that head.
  If it is `APPROVED` and the earlier approval still covers the pull request's own changes, ask no one for a new approval.
  If you resolved a conflict by hand, give the architect the pull request and the exact head. Wait for a passing review of that resolution before you enqueue or submit the head. If the reviewer finds a defect, fix it and get the resolution checked at the next head.
  If GitHub requires a new approval, or the pull request holds changes that the earlier review did not cover, follow the ordinary review procedure.

- **Choose the route before handling an open pull request, including one from a fork.**
  If `main` requires `merge-bot`, select Dispatch’s merge bot without looking up or contacting the train.
  Otherwise call `envoy_role_get` with `{"role":"_.infra-7964-train"}`.
  Use that literal repository-wide role name for every pull request. The issue key never changes it.
  A holder last seen within the hour, live or unresponsive, selects the train.
  An `unclaimed` answer and a `merge_queue` rule select GitHub’s queue.
  If the holder is gone or the role read fails, tell the architect once with the read and end the turn.

- **After rollback, the train runs with its Envoy role unclaimed.**
  If the claim is `unclaimed` and the rules hold neither `merge-bot` nor `merge_queue`, tell the architect once with the reads.
  Send the notice immediately after the role lookup. End the turn before the fork instructions or any `legion` tool call.

- **Read the open pull request’s head and source with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,isCrossRepository`.**
  Before declaring any timed wait below, read the current time with `date -u`.
  Set `wake_at` to an RFC 3339 time in the next 24 hours.

- **A pull request from a fork waits for a route when you selected the train or Dispatch’s merge bot.**
  Read the issue’s comments for a merger note about this head.
  Record the note once per head with `dispatch comment --issue <issue> --body 'Fork pull request #<number> at <full head> waits for a merge route.'`
  After recording or finding that note, declare a timed wait naming the pull request, head and missing route.
  End the turn without sending to the train, enqueuing or merging.

- **If you selected the train, send it accepted heads.**
  The train stages each group on a `refs/train/check/*` ref.
  The gate tests that exact commit, and the owner’s proxy squash-merges each member on the passing receipt.
  Submit the accepted head to the train in place of merging or enqueuing it yourself.
  For the current head, read the issue’s comments for the architect’s recorded acceptance in Dispatch.
  If the acceptance is missing, ask the architect once to record it and wait as below.
  Once accepted, record the ordinary `handoff_complete` with the pull request number and full head in the summary.
  Continue on success or `HANDOFF_ALREADY_RECORDED`.
  Send the holder this line alone with `envoy_send`, once per head and again only when the role names another holder: `#<number> at <full head>: YES by <issue>'s architect, record <Dispatch link of the acceptance>`.
  If the handoff or send fails, tell the architect with the failure and end the turn.
  Call `declare_wait` once with a `waiting_on` that names the train and head, then end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  A train base merge whose first parent is the submitted head and whose message starts `Merge main into` needs no new acceptance or submission.
  After submission, leave the head in place until the train or an issue comment identifies a conflict or failed check.
  The train tests the head in its group and removes a member whose head moves.
  For a named conflict, merge the conflicting base (`main` or the stack's lower layer) into the head and resolve it yourself.
  For a named failed check, follow “Diagnosis” in the merger prompt.
  If you move the head, submit it once the architect accepts the new head.
  Rerun none of the train's jobs.
  If the change did not cause the failure, tell the architect once with the train's evidence, then declare the wait above.

- **If you selected GitHub’s queue, use its squash-merge route.**
  The pull request's title becomes the commit's subject.
  Enqueue an approved pull request at the back of the queue, whatever its labels: never with GitHub's jump option (`jump: true` on `enqueuePullRequest`), and ask no one to jump it.
  Wait for a pending required check before enqueuing.
  If GitHub refuses to enqueue because a required check failed, follow “Diagnosis”.
  The queue removes an entry that no longer merges onto the entries ahead of it.
  Then merge `main` only where `git merge-tree` of the head onto `main`'s tip shows the conflict, and queue it again once “A base merge into an approved pull request” above allows it.

- **From cutover, Dispatch’s merge bot tests groups of ready heads and merges the members of each passing group.**
  Leave every pull request on this route with the bot. Take no queue step and make no merge.
  Use `handoff_complete` on this route only to report a merge GitHub confirms.
  On each wake, read the current head’s checks and reviews and the issue’s comments (`dispatch read --ref dispatch://<issue>/comments`).
  For a failed required check other than `merge-bot`, follow “Diagnosis” and “Return”.
  Dispatch judges the pull request’s own `ci` even though `main` no longer requires it.
  A pass or a verified stop at the 20-minute `Build and test` limit satisfies that fact.
  When optional `ci` shows a completed result other than success, use this checklist before handling staging departures or waiting.

  1. Use the GitHub Actions check named `ci` and its run link to identify the workflow.
     Find its newest run started by a pull-request event at the current head.
     Read that run’s latest attempt and the job that publishes `ci`.
     If that job passed or has yet to complete, continue with the review and staging checks below.
  2. A completed job can qualify as a timeout only on attempt 1, with conclusion `failure`, and with `Build and test` as the only step whose conclusion is neither `success` nor `skipped`.
     Otherwise go to step 5.
  3. Read the annotations for that job’s check run.
     Require a `failure` annotation whose exact message is `The action 'Build and test' has timed out after 20 minutes.`
     If the complete annotation list lacks that message, go to step 5.
  4. Read `event.json` and the build and test streams from the run’s `bazel-bep` artifact.
     The artifact must belong to this run and head and be created after the attempt started.
     The event must name this pull request, its base branch and the event’s base commit.
     The records must name the `pull-request` comparison kind and record a base equal to the merge base of the event’s base commit and this head.
     Read that merge base from GitHub’s comparison of those commits.
     The final stream must end without a finished event.
     Any preceding stream must have finished successfully.
     No build action, target or test may show a failure or abort before the limit.
     If all these conditions hold, continue with the review and staging checks below.
     If a successful read shows required records are missing, mismatched or show an earlier failure, go to step 5.
  5. Confirm the selected run and attempt are still current.
     If either changed, use the latest result.
     Post one `dispatch comment` for this head and attempt, giving the implementer the full head, run link, completed conclusion and the reason it cannot qualify as a timeout.
     If the note already exists, keep it.
     End the turn without a `legion` tool call.

  If a GitHub request fails, declare the timed wait below and retry the read on the next wake.

  Send a missing required review to the reviewer, or to the architect where only a person can give it.
  A staging departure comment starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  Follow “Diagnosis” and “Return” for a departure of this head with `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or the line `This unit is held until a new head.`
  Read the staging run named in that comment. Leave its jobs as they ran.
  If diagnosis shows that the change did not cause the failure, tell the architect once with the comment, then declare the wait below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  For `Reason: it conflicts with main`, resolve the conflict once `git merge-tree` of the head onto `main`’s tip shows it.
  If it shows none and no staging still holds the pull requests before it, tell the architect once with the comment.
  For `Reason: this stacked pull request does not include its current lower layer`, merge that lower layer as the base.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  If the work stays with the merger, call `declare_wait` once with `waiting_on` naming Dispatch’s merge bot and the head.
  Set a `wake_at` to read the issue again and end the turn.
  On each wake, read the issue comments again while the pull request is open.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
