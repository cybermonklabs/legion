## In cybermonklabs/legion

| Kind of issue | Invoke |
| --- | --- |
| A merge-only hold from the train, the merge window’s check (`Legion merge order` or `merge-window`), `merge-bot` or Dispatch verification | Wait on the merge route and head. Continue your assigned checks. A hold alone starts no retry or return. |
| A required CI job fails, a merge group fails, or the train reports a failed check | Follow “Diagnosis” in the merger prompt and the route’s instructions below. |
| Any pull request | `skill://verification-before-completion` before you report its merge or push a base merge into it |

- **For a pull request of cybermonklabs/legion whose trunk is `main`, read the effective rules on each wake, and the pull request as “Reads on a wake” says.**
  Its trunk is `main` when it is based on `main`, or when it is a layer of a GitHub stack whose trunk is `main`.
  Read all pages of the rules with `gh api repos/cybermonklabs/legion/rules/branches/main`.
  If GitHub reports the pull request merged, follow “After GitHub confirms each merge” under “Working with Legion”.
  If the rules read fails, tell the architect what the read showed and end the turn.
  A pull request into any other branch, such as a task's pull request into its tree's join branch, and a pull request of another repository take your role's steps as they stand, whatever legion's `main` rules hold.

- **Reads on a wake.**
  Add no subscription for these reads: they set which GitHub reads a wake makes, not which events wake you.
  On each wake, read the rules, and on the merge bot’s route the current head’s checks.
  Read the pull request in the first turn of your assignment, after a relaunch, and on the first wake after a `wake_at` you set has passed, whether that deadline or an event woke you.
  Where your wait sets no `wake_at`, also read it, and on the merge bot’s route the head’s reviews, on each wake by a message, a Legion notice or a comment that mentions your role.
  After that, read it on a wake where the wake’s event shows that it may have changed, or where a line below asks for it.
  A pull request event shows that when it closes, reopens or merges the pull request, or when its `head_sha`, `base_ref`, `stack_base_ref` or `draft` differs from your last read.
  A message, a Legion notice, or a comment that mentions your role, shows that when it says, or asks whether, the pull request merged, closed or has a new head.
  Any other event shows that when its `head_sha` or `sha` is not the head you last read.
  Any other event with neither field, such as another Legion notice, shows no change.
  A pull request event that changes none of these, such as a label, an assignee, a review request or a title edit, shows no change.
  Skip a pull request read only where you followed `github.cybermonklabs.legion.pr.<number>` (`github.cybermonklabs.legion.pr.<number>.>` includes it) before your last read of it; otherwise read it on each wake.
  A move of the base sends no pull request event: on a wake that skips the pull request read while it is open, run `git fetch origin <base> <head you last read>` and `git merge-tree --write-tree origin/<base> <head you last read>`, where `<base>` is its `base_ref` (`main`, or a stack layer’s lower layer).
  If either command exits non-zero, whether from a conflict or a failure, read the pull request.
  On the merge bot’s route, read the head’s reviews in the first turn, after a relaunch, on the first wake after the route became the merge bot’s, on the first wake after a `wake_at` you set has passed, on a wake by a review event, and when the head moves.
  On the merge bot’s route, skip a review read only where you followed `github.cybermonklabs.legion.pr.<number>.review` (or `github.cybermonklabs.legion.pr.<number>.>`) before your last read of the reviews; otherwise read them on each wake.
  Before you send a missing required review to anyone, read the head’s reviews once, unless that wake already read them.
  The train route makes no per-wake check or review read: “Diagnosis” still reads a failed check, and a base merge still checks the approval GitHub requires at the new head.
  If you do not know the head you last read, or whether you followed its topic before that read, read it.
  On a wake that makes a write or a verdict, such as a `READY`, a `hold #<number>` line, a pushed base merge, a return or a notice to the architect, read the pull request’s live head once first, unless that wake already read it.
  If the live head is not the head you judged, make no verdict on the old head.
  The issue’s comments are Dispatch’s, not GitHub’s: read them on each wake as the routes below say.
  The merge bot’s departure comment mentions no role, so it wakes no one.

- **A base merge into an accepted pull request, on every route below.**
  Use the merger prompt's conflict worker classification to decide whether the planned attestations and acceptance stand.
  Check any approval GitHub requires at the new head separately.
  On the train route and the merge bot's route, wait for no review of a join by hand.
  If it changes program code in a way you are not sure of, send the architect its head for a comment-only review beside the landing (`COMMENT`, never `REQUEST_CHANGES`), so that nothing of that review holds the head.
  Repair what that review finds, after the landing if it landed first.

- **Choose the route from those rules before handling an open pull request, including one from a fork.**
  If `main` requires `merge-bot`, alone or beside the merge window’s check (`Legion merge order` or `merge-window`), Dispatch’s merge bot merges: select it without looking up or contacting the train.
  Otherwise the train merges: call `envoy_role_get` with `{"role":"_.infra-7964-train"}` alone, and wait for its answer before any other call.
  Use that literal repository-wide role name for every pull request.
  The issue key never changes it.
  A holder last seen within the hour, live or unresponsive, selects the train.
  If the role is unclaimed, its holder is gone or the role read fails, no route takes the pull request.
  Then send the architect one notice with the rules and the role read, read nothing more than “Reads on a wake” asks, and end the turn.

- **When “Reads on a wake” asks for a pull request read, read its head and source in one call with `gh pr view -R cybermonklabs/legion <number> --json headRefOid,baseRefName,isDraft,state,mergedAt,isCrossRepository`, adding any field a step below needs.**
  Make each wait below as “In an issue's pod” says.
  Where a wait takes a time, read the current time with `date -u` first.

- **A pull request from a fork waits for a route.**
  Neither the train nor Dispatch’s merge bot takes one.
  Read the issue’s comments for a merger note about this head.
  Record the note once per head with `dispatch comment --issue <issue> --body 'Fork pull request #<number> at <full head> waits for a merge route.'`
  After recording or finding that note, wait on the pull request, its head and the missing route.
  End the turn without sending to the train, enqueuing or merging.

- **If you selected the train, it lands an ordinary pull request without your message.**
  It squash-merges a pull request into `main` that is approved, not a draft, conflict-free and not held, once `ci` and its compile check pass at the head.
  On each wake, read the issue’s comments for a reason to wait and a recorded hold.
  Leaving it to the train is its submission, also while your hold stands: record the ordinary handoff where “Route” asks for one, wait once on the train and the head, and end the turn.
  If the pull request repairs a fault in production or on `main`, and the issue’s comments give no reason to wait other than a recorded hold whose condition is met, send the holder one message with `envoy_send` before that wait: its first line is `READY #<number> <full head> REPAIR OF PRODUCTION` or `READY #<number> <full head> REPAIR OF MAIN`, and its second line names the fault.
  A repair that must wait sends its hold first, as below.
  The train lands a repair before other pull requests, a repair of `main` first.
  Send that message again for each new head, and record its first line in the issue’s comments as below.
  When the wait ends, read the pull request as “Reads on a wake” says; wait again until it merges.
  Move the head only to resolve a conflict yourself, or for a failed check: follow “Diagnosis”, read the train’s comment on the pull request for its compile check, and rerun none of its checks.
  If the change did not cause the failure, tell the architect once with the evidence and wait as above.

- **On the train route, hold your issue’s pull request when its change must wait.**
  If it deletes or rewrites production data, or must land after another change, send the train’s holder `hold #<number> until <condition>` alone with `envoy_send`, before its approval, or at once if already approved.
  The train answers a hold with one line, `hold #<number> recorded`.
  Send the hold again only if no answer comes within 10 minutes.
  Record each line you send, exactly and in backticks, and each answer in the issue’s comments.
  End the hold once its condition is met at the current head and the issue’s comments give no other reason to wait: with `READY #<number> <full head>`, or with the repair message above for a repair.
  The train takes a `READY` for that head alone: after each later push, send a new one for the new head.
  The issue’s architect, merger or implementer may send the hold or the `READY`, and the train follows the latest line from the issue: your `READY` also ends a hold that the architect sent.
  No label, title or Dispatch acceptance is a hold.
  Nobody holds another owner’s pull request, and nobody holds a family of pull requests by branch prefix without the word of each owner.

- **If you selected Dispatch’s merge bot, it tests groups of ready heads and merges the members of each passing group.**
  Leave every pull request on this route with the bot.
  Take no queue step and make no merge.
  Report on this route only a merge GitHub confirms, or return a failed required CI check as “Return” in the merger prompt describes.
  On each wake, read the current head’s checks and the issue’s comments (`dispatch read --ref dispatch://<issue>/comments`), and its reviews as “Reads on a wake” says.
  For a failed required check other than `merge-bot` and the window’s check, follow “Diagnosis” and “Return”.
  Where `main` requires the window’s check, read it as “Route” in the merger prompt says: `Legion merge order` first, and `merge-window` only where the head has no `Legion merge order` run.
  A read of it that has not passed, such as a failed, pending or `action_required` run, or a head with no run of either name, is a hold of the merge window: wait on it, and return nothing for it.
  If a GitHub request fails, wait as below and retry the read on the next wake.
  Send a missing required review to the reviewer, or to the architect where only a person can give it.
  A staging departure comment starts `#<number> at <first 12 characters of the head> left merge bot staging` and holds a `Reason:` line.
  Follow “Diagnosis” and “Return” for a departure of this head with `Reason: the failed test reads a file that this pull request changes`, a `Reason:` that starts `its staging held only it`, or the line `This unit is held until a new head.`
  Read the staging run named in that comment.
  Leave its jobs as they ran.
  If diagnosis shows that the change did not cause the failure, tell the architect once with the comment, then wait as below.
  At each end of that wait, read the comments again, and tell the architect again only if a comment names a different cause or a new head.
  For `Reason: it conflicts with main`, resolve the conflict once `git merge-tree` of the head onto `main`’s tip shows it.
  If it shows none and no staging still holds the pull requests before it, tell the architect once with the comment.
  For `Reason: this stacked pull request does not include its current lower layer`, merge that lower layer as the base.
  A departure with any other `Reason:` and without the line `This unit is held until a new head.`, such as `the staging work was cancelled 3 times`, needs nothing: the bot tests the same head again.
  If the work stays with the merger, wait once on Dispatch’s merge bot and the head, and end the turn.
  On each wake, read the issue comments again while the pull request is open.

- **Heavy runs outside the pod and CI:** Run `"$LEGION_REMOTE_TEST" --ref "$commit" --bazel "$label"` with the full pushed commit ID and test label.
  Use `"$LEGION_REMOTE_TEST" --help` for other modes instead of writing a Job runner.

- **After a merge of `main` that touched `bun.lock`**, take one side whole.
  Commit what `bun install` writes only when it holds just the lines that the change explains, `lockfileVersion` has not moved, and no entry names a registry other than npm's.

- **A base merge across a structural move** uses `legion-carry` (`tools/moves/`).
