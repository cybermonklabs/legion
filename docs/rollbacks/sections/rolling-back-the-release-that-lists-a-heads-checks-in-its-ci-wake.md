# Rolling back the release that lists a head's checks in its CI wake

This release ends the task of a CI settlement wake with the list of the head's checks, where an earlier release ended it with a sentence that told the role to read the checks.
An earlier release retells a queued wake's task when a cancel of an idle release drops the wake (`CancelledWakeTask` in `internal/workflow/wake.go`), and it retells only a task that begins with the text it would write itself.
A task this release wrote does not begin so, so the earlier release's cancel resumes that role with no task, and the role learns of the settlement only at the head's next one.
Before the earlier image is pinned, let the queued starts of CI wakes deliver: `select count(*) from outbox where kind = 'supervise' and payload->>'wakeKind' = 'checks'` reads 0 once they have.
A rollback that does not wait takes that cost for each such start a cancel then drops.

The index this release adds, `pod_resumes_woken_claim` (migration `20261215160039`), is read by nothing of an earlier release, so it can stay; to drop it, run that migration's way back, the block at the end of its header, with the daemon stopped.
Nothing else of this release needs a rollback step.
The listener's settlement carries `app_id` on each run, and the daemon keeps it on its record of each run as `appId`: an earlier daemon ignores both and drops `appId` at its next write of the row.
A role message that this release holds for a role a wake is bringing back, or brought back, is ended undelivered by the earlier release, as it ended every such message.
A role message this release holds behind an older one to the same role is published by the earlier release at its next attempt, whatever the order.
This change writes no column, so no dump and no `alter table` belong here.
