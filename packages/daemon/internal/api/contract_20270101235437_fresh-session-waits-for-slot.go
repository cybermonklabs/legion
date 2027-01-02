package api

// 20270101235437 fresh-session-waits-for-slot: a fresh session (`POST /legion/v1/claims/fresh-session`, and
// `POST /legion/v1/operator/claims/{token}/retry` with `freshSession`) of a stopped or ended phase worker, whose
// claim is `queued`, starts no process while its issue holds no admission slot and its phase keeps one. The claim
// stays `queued` with its session left behind, its phase's start waits for the slot, and `phaseNotRestarted` says so
// and names the issues that its issue waits on, as entry 20261127094305 has it for a failed claim. That entry let a
// stopped claim run again at once without its task. Nothing changes for a claim with a process, which a fresh session
// replaces, nor where the issue holds its slot. A fresh session of a claim that runs nothing now also refuses, before
// it leaves the session behind, when another claim holds that session and its role, or the record no longer asks the
// claim for its step, as it does for a running one. No route, request field or answer key moves; TestAFreshSessionLeavesAStoppedWorkersWaitingIssueAbleToGetASlot and
// TestAFreshRetryOfABlockedIssuesWorkerStartsOnceTheBlockerIsDone hold it. Why: a new conversation gives an issue that
// is still blocked no leave to start.
const freshSessionWaitsForSlotContract = 20270101235437

func init() {
	registerEntry(contractEntry{id: freshSessionWaitsForSlotContract, slug: "fresh-session-waits-for-slot"})
}
