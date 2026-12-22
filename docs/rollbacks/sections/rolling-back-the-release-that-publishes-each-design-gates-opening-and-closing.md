# Rolling back the release that publishes each design gate's opening and closing

This release adds no outbox kind and no migration.
Each write of a design gate that moves one step's answer, open or closed (`record.GateOpen`), queues a state event (`state_change`) whose changes are `designGate`, each naming its step as `step`: a registration, a person's approval, a newer version, a verdict, the clear of a generation, which takes each step to `null`, and the boot's reset after an earlier release's boot, whose moves the boot queues right after its boot event.
Dispatch reads the change and keeps no row of it, so the daemon and Dispatch deploy in either order.

**A queued state event that names `designGate` must be deleted before the earlier image is pinned.**
An earlier release decodes an outbox payload strictly (`record.DecodeOutboxPayload`, `DisallowUnknownFields`), knows no change's `step`, and its check of a state change refuses a field outside its six, so such a row fails its decode at every attempt, logs the failure each time and never finishes.
It holds back every later state row of its project, so Dispatch would hear no state event of the project again, the earlier release's own boot event included.
Run [design_gate_states_way_back.sql](../../../packages/daemon/internal/store/design_gate_states_way_back.sql) with the daemon of the project that rolls back stopped, before its earlier image is pinned, with `<PROJECT>` replaced by the project's key: `project` in its `legion.yaml`, the part of each of its issue keys before the hyphen, such as `LEGION`.
A state row carries that key alone in place of an issue key, which the same predicate reads.

From the repository root, print the procedure for inspection with the project's key in place of `LEGION`, then run it through the credential-free URL and `PGPASSFILE` described in [Reaching the daemon's database by hand](../../kubernetes/reaching-the-daemons-database-by-hand.md#reaching-the-daemons-database-by-hand):

```sh
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/design_gate_states_way_back.sql
sed 's/<PROJECT>/LEGION/g' packages/daemon/internal/store/design_gate_states_way_back.sql |
  PGPASSFILE=<pgpass file> psql '<postgres_url>' -X -v ON_ERROR_STOP=1
```

`internal/store`'s `TestTheDesignGateStatesWayBackLeavesWhatTheReleaseBeforeReads` runs that SQL artifact over queued state rows of two projects: the release before takes each row it leaves of the project that rolls back, and each row of the other project stands as this release queued it.

The statement deletes the row: no write of this release queues `designGate` beside another field, so the row carries nothing else.
Dispatch reads each project's state events in sequence order (`stateMessage.unfollowed` in `packages/envoy/internal/dispatch/legion/state_message.go`), so the first message after a deleted row starts past the sequence Dispatch expects, and Dispatch takes the daemon's whole state again (`GET /legion/v1/state`).
A message that carried rows on both sides of a deleted row skips a sequence inside it: Dispatch refuses that message, logging `legion intake: decode a state message; acknowledging it` at ERROR, and the next message is then the gap that makes the whole read.
The earlier release queues a boot event when it starts, after every row still queued, so that whole read comes at the latest with that event.
What the deleted rows cost is the time of each opening and closing they named, which no other record keeps; the earlier release publishes none either, and the roll forward does not restate them.
The statement names the project, so a daemon of another project left on this release keeps its rows.
