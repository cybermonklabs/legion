# Rolling back the release that names a blocked_by cycle

The release of contract entry 20261220050804 (blocked-cycle-and-merge-read) writes a field, `cycle`, on a row of `blocked` in the controller tick notice: the issue above the row's issue on its own Dispatch parent chain that one of its own blocked_by links names while that issue waits for it.
The release of contract entry 20261225061029 (dispatch-eligibility-and-order) writes no `cycle`: its daemon keeps only Dispatch's `eligible` answer and no blocker keys, so it cannot see such a link. Only a tick notice that a daemon of a release from 20261220050804 up to that one queued can still carry the field.
An earlier release decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and knows no such field, so a tick notice still queued at the rollback that names a cycle fails on its backoff for ever and the tick reaches nobody.
With the daemon of the project that rolls back below 20261220050804 stopped, before the earlier image is pinned, run [`blocked_cycle_way_back.sql`](../../../packages/daemon/internal/store/blocked_cycle_way_back.sql) with `<PROJECT>` replaced by that project's key, `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
It takes `cycle` off each row of `blocked` of each queued controller notice of that project and leaves every other field, every other row and every other project's notices as they are, and a second run changes nothing (`blocked_cycle_way_back_test.go` beside it runs it over a store). Where no notice carries the field it changes nothing.

What the strip costs is one word of one wake: the tick that row carries then names the child of the cycle as waiting on the issue above it, as the earlier release names it, and the next tick of the daemon that runs is whole again.

Nothing else of this release needs a rollback step.
No daemon of 20261225061029 or later serves `admission.blocked[].cycle` at any contract. The held word `root_merge_read` is served by a daemon of 20261220050804 or later alone, and the route serves `tree_closed` in place of the word for a caller whose plugin is below that entry.
A tick notice still queued with a held row of `root_merge_read` needs no strip: the earlier release decodes the word as the string it is.
The pass reason `operator_tree` is a word of the daemon's log line alone, and the operator clause of a waiting root's `waitingLine.reason` is text the new daemon renders and stores nowhere.
This change writes no column and runs no migration, so no dump and no `alter table` belong here.
