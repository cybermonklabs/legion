package api

// 20261211075210 stored-run-completion changes completionPhase selection to the immutable run
// the claim runs, or last ran, at the issue's generation (record.Store.RunOfClaim, Run.Phase).
// completionStanding scopes the plan to that run's task, else the task that merges. A claim whose
// run names no task of the current plan has no completion phase. An architect with no stored run
// retains the task-standing fallback. Other claims with no run have no phase. The selector guesses
// neither from a worker role nor from the issue's visible phase, and ignores earlier generations.
//
// The record's claim, issue, phase rows, plan, run and retro share one repeatable-read snapshot.
// The completion route recomputes selectCompletion in its own snapshot, so equal stored state
// gives equal GET and POST selection, not authority across intervening changes. An ended retro
// run remains a retro completionPhase even when an independent after-close retro is being served.
// completionRetroReport keeps entry 20261207105549's separate served-retro and replay semantics.
// It neither changes completionPhase nor authorizes a report. Every grant, task, generation,
// worker and entry fence remains in force.
//
// For an implementer claim whose newest run is an ended retro, completionPhase is retro rather
// than implementing. After that retro's report is recorded, a late unrated call takes the
// phase-completion route. With its task in merging or held from merging, the phase gate refuses
// it with 409 HANDOFF_NOT_CURRENT_PHASE, not 400 MISSING_FIELD for an absent implementation
// commit. That refused phase completion spends its key and queues no outbox row.
//
// No wire field or enumeration is added. Entry 20261207105549 still removes both whole fields for
// older strict readers. The legion tool reads these descriptors in legion-phase-ops.ts and
// handoff-record.ts. This entry versions the selector change without rewriting the merged entry.
// Existing pods and plugins read the same wire shape and refusal codes, so DaemonAPIFloor does
// not move: it stays the reviewer-own-clone entry (reviewerOwnCloneContract).
const storedRunCompletionContract = 20261211075210

func init() {
	registerEntry(contractEntry{id: storedRunCompletionContract, slug: "stored-run-completion"})
}
