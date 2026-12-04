
A `checks-red` notice means the daemon asked a role to merge the base forward onto a conflicting head.
The issue keeps the phase the notice names.
The reason is `merge-next` in `merging`, `base-rules-unread` when the rules could not be read, `base-requires-current` for a strict rule, or `required-check-not-green` when a required check lacks a green result.
The daemon asks the implementer before `merging` and the merger in `merging`.
An active testing or review round continues for all of these reasons.
When no merge is requested, the daemon waits for the phase owner's session and tells it once for that head.
The owning architect receives the notice when no worker owns the phase.
A later launch receives the notice only while the same conflict and phase still apply.
An undelivered notice goes to the new owner if the phase changes and the conflict still applies.
If a reviewer completes its technical review but required CI cannot run on the conflicting head, the daemon can request the merge without advancing the issue.
The technical review is not an approval.
If a decisive read needs no merge, you receive one `review-stuck` notice with summary `GitHub's merge state for the head`.
If no read decides, the first entry sweep at or after 30 minutes from completion sends the notice with summary `the wait for a merge-state answer expired`.
Do not accept code with failed required checks.
In `retro`, or in `accepting` when no task step follows, the confirmed conflict waits for the merger.

The requested role merges the base and pushes without completing a phase for the merge itself.
If the daemon holds a worker's workspace writes while the merge runs, the worker keeps its session and turn.
When the merge lands, the worker reads the new head.
A forward merge after approval requires no new review from Legion.
In `accepting`, read the head that the merge left and sign it off without waiting for a new approval.
A reviewer step that has not run reviews the head when its turn comes.
In `merging`, the merger follows the repository's required checks and reviews.
You do not start any role for the merge.
