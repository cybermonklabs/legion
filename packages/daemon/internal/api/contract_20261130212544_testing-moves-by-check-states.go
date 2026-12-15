package api

// 20261130212544 testing-moves-by-check-states: Dispatch's check states, carried by
// check.state_changed events at the head the tester's test record names, decide the testing move
// once the daemon holds every state event through the record's check_states_serial. The move
// waits while a check of the head's set has no state, or no result while its CI job runs. It
// goes on when every check reads yes; otherwise it goes back to the step returnTo named or the
// first implementation step before the tester, with a task naming each check that does not pass.
// The tester's notice of testing carries head, waits_for, waiting and failing. This entry adds no
// table row.
func init() {
	registerEntry(contractEntry{id: 20261130212544, slug: "testing-moves-by-check-states"})
}
