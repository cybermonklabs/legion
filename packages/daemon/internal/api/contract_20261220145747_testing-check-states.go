package api

// 20261220145747 testing-check-states: Dispatch's check states can decide the testing move. A
// tester's completion of testing still carries the verdict pass or fail on every plugin contract
// (400 TESTER_VERDICT_REQUIRED), names returnTo only with fail (400 RETURN_TO_NEEDS_FAIL), and is
// refused before the daemon writes its test record, so a refused completion leaves no record.
// Its commit, whatever its form, changes nothing of whether it is taken, as before this entry;
// no check state names a commit that is not a whole commit id (commitid.Valid), so on a record
// that carries a serial such a commit holds the move, and the move's bound tells the architect.
// Where Dispatch's answer to that write carries `check_states_serial`, the workflow judges the
// completion by its verdict as sent and takes it, the tester's phase row holds no verdict, and
// the check states, carried by check.state_changed events at the head the test record names,
// decide the move once the daemon holds every state event through that serial: the move waits
// while a check of the head's set has no state, or no result while its CI job runs; it goes on
// when every check reads yes; otherwise it goes back to the step returnTo named, or the first
// implementation step before the tester, with a task naming each check that does not pass. The
// tester's notice of testing carries head, waits_for, waiting and failing. The answer of such a
// completion carries `notice`, `{"code": "VERDICT_NOT_TAKEN", "message": ...}`, which says the
// check states decide and the verdict was not taken; it is never a refusal, and it is the one key
// this entry adds to an answer, which a caller below this entry is served without (shapeAnswer).
// Where the answer carries no serial, as every record of a Dispatch that stores none does, the
// verdict decides the move as before. The completion's key keeps the verdict as sent in both. A
// tester's completion sent again after the move it was taken for sent its task back is found
// under its key at the pass it was taken at and answered 409 HANDOFF_ALREADY_RECORDED. A tester's
// completion of a step its task left after that step took one is answered 409
// HANDOFF_NOT_CURRENT_PHASE with its key spent, so the same completion sent again is answered 409
// HANDOFF_ALREADY_RECORDED. None of these writes a test record.
const testingCheckStatesContract = 20261220145747

func init() {
	registerEntry(contractEntry{id: testingCheckStatesContract, slug: "testing-check-states"})
}
