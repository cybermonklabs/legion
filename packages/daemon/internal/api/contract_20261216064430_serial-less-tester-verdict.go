package api

// 20261216064430 serial-less-tester-verdict: POST /legion/v1/handoff/complete judges a tester's
// completion of testing by its test record. A record that carries check_states_serial moves by
// Dispatch's check states, as testing-completion says. A record that carries none, written by a
// Dispatch that publishes no check states, moves by the tester's verdict: the completion must carry
// pass or fail on every plugin contract (400 TESTER_VERDICT_REQUIRED), names returnTo only with fail
// (400 RETURN_TO_NEEDS_FAIL) and failedTasks only with fail (409 FAILED_TASKS_NEED_FAILURE), needs
// no tested head, and its key keeps the verdict segment. A completion the release before recorded,
// sent again naming the same record, is answered 409 HANDOFF_ALREADY_RECORDED before any of those
// refusals. No refusal records anything. This entry adds no table row.
const serialLessTesterVerdictContract = 20261216064430

func init() {
	registerEntry(contractEntry{id: serialLessTesterVerdictContract, slug: "serial-less-tester-verdict"})
}
