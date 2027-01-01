## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge-only hold from the train, the merge window’s check (`Legion merge order` or `merge-window`), `merge-bot` or Dispatch verification | Wait on the merge route and head. Continue testing and review. A hold alone starts no retry or return. |
| A required CI job fails, a merge group fails, or the train reports a failed check | Follow “Diagnosis” in the merger prompt and the route’s instructions below. |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the pull request and the effective rules on each wake.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read all pages of the rules with `gh api repos/cybermonklabs/legion/rules/branches/main`.
  If GitHub reports the pull request merged, follow “After GitHub confirms each merge” under “Working with Legion”.
  If the rules read fails, tell the architect what the read showed and end the turn.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **A base merge into an approved pull request, on every route below.**
  After you push a merge of `main` or of a stack's lower layer, read `reviewDecision` at that head.
  If it is `APPROVED` and the earlier approval still covers the pull request's own changes, ask no one for a new approval.
  If you resolved a conflict by hand, give the architect the pull request and the exact head. Wait for a passing review of that resolution before you enqueue or submit the head. If the reviewer finds a defect, fix it and get the resolution checked at the next head.
  If GitHub requires a new approval, or the pull request holds changes that the earlier review did not cover, follow the ordinary review procedure.

- **Choose the route from those rules before handling an open pull request, including one from a fork.**
  If `main` requires `merge-bot`, alone or beside the merge window’s check (`Legion merge order` or `merge-window`), Dispatch’s merge bot merges: select it without looking up or contacting the train.
  Otherwise the train merges: call `envoy_role_get` with `{"role":"_.infra-7964-train"}` alone, and wait for its answer before any other call.
  Use that literal repository-wide role name for every pull request. The issue key never changes it.
  A holder last seen within the hour, live or unresponsive, selects the train.
  If the role is unclaimed, its holder is gone or the role read fails, no route takes the pull request.
  Then send the architect one notice with the rules and the role read, read nothing more, and end the turn.

- **Read the open pull request’s head and source with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,isCrossRepository`.**
  Before declaring any timed wait below, read the current time with `date -u`.
  Set `wake_at` to an RFC 3339 time in the next 24 hours.

- **A pull request from a fork waits for a route.** Neither the train nor Dispatch’s merge bot takes one.
  Read the issue’s comments for a merger note about this head.
  Record the note once per head with `dispatch comment --issue <issue> --body 'Fork pull request #<number> at <full head> waits for a merge route.'`
  After recording or finding that note, declare a timed wait naming the pull request, head and missing route.
  End the turn without sending to the train, enqueuing or merging.

- **If you selected the train, send it accepted heads.**
  Submit the accepted head to the train in place of merging or enqueuing it yourself.
  For the current head, or the last head before your merges of main, read the issue’s comments for the architect’s recorded acceptance in Dispatch.
  If the acceptance is missing, ask the architect once to record it and wait as below.
  Once accepted, record the ordinary handoff where “Route” in the merger prompt asks for one.
  Send the holder one message with `envoy_send`, once per head.
  Send it again only when the role names another holder, or when a wait ends and the train has neither merged the head nor answered.
  Its first line is `READY <number> <full head>`.
  If the pull request repairs a fault in production or on `main`, that line ends with `REPAIR OF PRODUCTION` or `REPAIR OF MAIN`, and the next line names the fault.
  Without that, the train lets it wait behind other heads for a compile check, which a repair skips.
  Below these lines stand the Dispatch link of the acceptance and the link or id of each run that covers the changed packages, with the cause of each red test.
  Send it once those runs have ended, because the train keeps out a head whose newest `READY` names a wait.
  If the handoff or send fails, tell the architect with the failure and end the turn.
  Call `declare_wait` once with a `waiting_on` that names the train and head, then end the turn.
  The train posts the merge commit on the issue when it merges the pull request: at each end of the wait, read the comments again for it, and while the pull request is not merged, declare a new wait.
  A train base merge whose first parent is the submitted head and whose message starts `Merge main into` needs no new acceptance or submission.
  After submission, leave the head in place until the train or an issue comment identifies a conflict or failed check.
  For a named conflict, merge the conflicting base (`main` or the stack's lower layer) into the head and resolve it yourself.
  For a named failed check, follow “Diagnosis” in the merger prompt.
  If you move the head, submit it with the acceptance above.
  Rerun none of the train's jobs.
  If the change did not cause the failure, tell the architect once with the train's evidence, then declare the wait above.

- **If you selected Dispatch’s merge bot, it tests groups of ready heads and merges the members of each passing group.**
  Leave every pull request on this route with the bot. Take no queue step and make no merge.
  Use `handoff_complete` on this route only to report a merge GitHub confirms, or to return a failed required CI check as “Return” in the merger prompt describes.
  On each wake, read the current head’s checks and reviews and the issue’s comments (`dispatch read --ref dispatch://<issue>/comments`).
  For a failed required check other than `merge-bot` and the window’s check, follow “Diagnosis” and “Return”.
  Where `main` requires the window’s check, read it as “Route” in the merger prompt says: `Legion merge order` first, and `merge-window` only where the head has no `Legion merge order` run.
  A read of it that has not passed, such as a failed, pending or `action_required` run, or a head with no run of either name, is a hold of the merge window: wait on it, and return nothing for it.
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
