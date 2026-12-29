# Rolling back the release that reads the slots

This release reads what each holder of an admission slot is doing, and since when: the slots reading of `legion state`, of `admission.slots` in its JSON body, and of the field `slots` of the controller's tick notice.
Its migration `20261121103000_slots_reading_times` adds the three times that reading dates a holder by, which the record did not hold before.
The table `issue_holds` holds when the hold of a held issue began.
The table `slot_waits` holds when a slot holder began to wait on another issue while it keeps its slot.
The column `claims.stopped_at` holds when a suspended or a retired claim stopped.
The earlier release names none of the three, so after a rollback each would go stale.

Stop every daemon of the database before running the rollback steps.

**A queued tick notice that carries `slots` must go before the earlier image is pinned.**
An earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and knows no field `slots`.
A tick notice still queued at the rollback then fails on every attempt, and the tick reaches nobody.
Run the way back in the header of `20261121103000_slots_reading_times.up.sql` with every daemon of the database stopped, in its place among [the ways back of the rollback](../kubernetes/the-ways-back-a-rollback-runs.md#the-ways-back-a-rollback-runs), before the earlier image is pinned.

The delete costs one tick: the next tick of the daemon that runs queues another.
The delete of the version row is what lets the roll forward run the migration again.
After the roll forward, each state that began before it reads with no time, as at the first upgrade.

**Every daemon sharing the database moves together.**
Several projects' daemons can share one database ([Daemon-launched controller](../kubernetes/daemon-launched-controller.md#daemon-launched-controller), step 3), and the two tables, the claims table and the outbox hold the rows of every project.
Upgrade, and roll back, every daemon of one database in the same change.
