package record

// OwnerSlot is the return of the live slot of the owner of the row's issue (OwnerClaim) to the App
// the rule names now (Postgres.OwnerSlotRole): the workflow queues it in the transaction that ends
// a run that held the slot (HoldsOwnerSlot), or holds that run's task, so the implement App leaves
// the slot at once rather than at the runtime's next refresh. The row carries nothing: its executor
// (the daemon's returnOwnerSlot) reads the rule when it runs, so a row that runs after a newer step
// started writes that step's App, never the one the row was queued for. It runs on the board lane
// beside the owner-step notices whose gate writes the same slot.
type OwnerSlot struct{}

func (OwnerSlot) OutboxKind() OutboxKind { return OutboxKindOwnerSlot }
