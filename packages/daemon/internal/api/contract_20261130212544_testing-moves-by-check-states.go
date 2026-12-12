package api

// 20261130212544 testing-moves-by-check-states: POST /legion/v1/handoff/complete ignores an older
// tester's verdict. At or above contract entry 20261208004537 the route refuses a phase
// completion with a verdict (VERDICT_NOT_TAKEN). Dispatch's check states, carried by
// check.state_changed events at the head the tester's test record names, decide testing once
// the daemon holds every state event through the record's check_states_serial. The move waits
// while a check of the head's set has no state, or no result while its CI job runs. It goes on
// when every check reads yes; otherwise it goes back to the step returnTo named or the first
// implementation step before the tester, with a task naming each check that does not pass.
// The reviewer's task names no "Tester's verdict:", and a phase-finished notice carries no
// verdict. The tester's notice of testing carries head, waits_for, waiting and failing.
// This entry adds no table row.
const testingMovesByCheckStatesContract = 20261130212544

func init() {
	registerEntry(contractEntry{id: testingMovesByCheckStatesContract, slug: "testing-moves-by-check-states"})
}
