package api

// 20261220145747 testing-check-states: Dispatch's check states can decide the testing move. A
// testing step is the tester's, or a step of the type testing of a role the issue's plan defines;
// such a role sends no report, so the daemon writes its step's test record with the completion's
// head and verdict as its body. A testing step's completion still carries the verdict
// pass or fail on every plugin contract (400 TESTER_VERDICT_REQUIRED for the tester, 400
// STEP_VERDICT_REQUIRED for a role of the plan), names returnTo only with fail (400
// RETURN_TO_NEEDS_FAIL), and is refused before the daemon writes its test record, so a refused
// completion leaves no record.
// Its commit, whatever its form, changes nothing of whether it is taken, as before this entry;
// no check state names a commit that is not a whole commit id (commitid.Valid), so on a record
// that carries a serial such a commit holds the move, and the move's bound tells the architect.
// Where Dispatch's answer to that write carries `check_states_serial`, the workflow judges the
// completion by its verdict as sent and takes it, the testing step's phase row holds no verdict,
// and the check states, carried by check.state_changed events at the head the test record names,
// decide the move once the daemon holds every state event through that serial: the move waits
// while a check of the head's set has no state, or no result while its CI job runs; it goes on
// when every check reads yes; otherwise it goes back to the step returnTo named, or the first
// implementation step before the testing step, with a task naming each check that does not pass.
// The notice of a testing step carries head, waits_for, waiting and failing, and no verdict. The
// answer of such a completion carries `notice`, `{"code": "VERDICT_NOT_TAKEN", "message": ...}`,
// which says the check states decide and the verdict was not taken; it is never a refusal, and it
// is the one key this entry adds to an answer, which a caller below this entry is served without
// (shapeAnswer). Where the answer carries no serial, as every record of a Dispatch that stores none
// does, the verdict decides the move as before. The completion's key keeps the verdict as sent in
// both. A testing step's completion sent again after the move it was taken for sent its task back,
// to an earlier step of any role, is found under its key at the pass it was taken at and answered
// 409 HANDOFF_ALREADY_RECORDED. A testing step's completion of a step its task left after that
// step took one is refused: where the task left the phase the completion is of, 409
// HANDOFF_NOT_CURRENT_PHASE with its key spent, so the same completion sent again is answered 409
// HANDOFF_ALREADY_RECORDED; where a role of the plan's task stands at another step of the phase
// step, 409 HANDOFF_NOT_CURRENT_STEP with its key unspent. A testing step's taken completion sent
// again under its key has its test record written again under that key with the body this send
// makes, which Dispatch replays where it is the body Dispatch holds and refuses otherwise (409
// HANDOFF_RETRY_CHANGED). Neither body holds the completion's summary: the tester's is its report,
// and a role of the plan's is its head and verdict, which the key holds too. So a resend that only
// rewords the summary is answered 409 HANDOFF_ALREADY_RECORDED for every testing step, and only
// the tester's resend with another report is answered 409 HANDOFF_RETRY_CHANGED. None of these
// leaves a second test record.
const testingCheckStatesContract = 20261220145747

func init() {
	registerEntry(contractEntry{id: testingCheckStatesContract, slug: "testing-check-states"})
}
