package record

// CheckStatesRead reads the row's issue's Dispatch event log after its cursor of check states
// (Store.CheckStatesSeqs) and applies each check.state_changed event in it, as the boot's catch-up
// of check states does for an issue it reads (internal/daemon's readCheckStatesOf). The daemon's
// write of an issue queues it where the write brings the issue into the set that catch-up reads,
// neither done nor lingering, from no record or from one outside the set: no boot read that
// issue's log, and the live stream may no longer hold the events Dispatch appended to it while the
// daemon was down, which a testing move's fence still counts (Store.StatesFenceReached). The row
// names nothing but its issue: each run reads on from the cursor the events applied before it
// raised.
type CheckStatesRead struct{}

func (CheckStatesRead) OutboxKind() OutboxKind { return OutboxKindCheckStatesRead }
