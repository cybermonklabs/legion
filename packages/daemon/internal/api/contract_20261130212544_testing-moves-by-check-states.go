package api

// 20261130212544 testing-moves-by-check-states: POST /legion/v1/handoff/complete keeps a
// tester's completion's verdict, pass or fail, which the route holds to that shape and the
// workflow does not read. Dispatch's check states, carried by check.state_changed events at the
// head the tester's test record names, decide the testing phase once the daemon holds every
// state event through the record's check_states_serial. The move waits while a check of the
// head's set has no state, or no result while its CI job runs. It goes on when every check reads
// yes; otherwise it goes back to the step returnTo named or the first implementation step before
// the tester, with a task naming each check that does not pass. The reviewer's task names no
// "Tester's verdict:", and a phase-finished notice carries no verdict. The tester's notice of
// testing carries head, waits_for, waiting and failing. No request or response shape moves, and
// the entry adds no table row: it changes what decides the testing move, not what a caller sends
// or reads.
const testingMovesByCheckStatesContract = 20261130212544

func init() {
	registerEntry(contractEntry{id: testingMovesByCheckStatesContract, slug: "testing-moves-by-check-states"})
}
