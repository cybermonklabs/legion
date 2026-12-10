package api

// 20261207081611 check-states-serial-required: POST /legion/v1/handoff/complete refuses a tester's
// new completion of testing whose test record carries no check_states_serial with 409
// CHECK_STATES_SERIAL_REQUIRED, on every plugin contract and before any fact, so nothing is
// recorded. The one exception is a completion the release before recorded, sent again naming the
// same record: its stored key, whose verdict segment is pass or fail, answers 409
// HANDOFF_ALREADY_RECORDED first, found at the issue's position now or, while the tester's row
// still holds that completion of its claim at the same record version, at the position that
// release keyed it at before its pass or fail moved the issue, and no entry fence refusal hides
// it. A serial of 0 is taken. Dispatch stores the serial on every test record it takes, 0
// for an issue with no state event yet, and the testing move decides only through it, so the
// tester writes again a record written before Dispatch stored one, and the completion that follows
// moves the issue. The route reads the test record before it decides TESTED_HEAD_REQUIRED, so a
// record that carries no serial is refused for its serial first. A tester below contract entry
// 20261208004537 may name returnTo whatever verdict it sends, which the route still takes and
// ignores. This entry adds no table row.
const checkStatesSerialRequiredContract = 20261207081611

func init() {
	registerEntry(contractEntry{id: checkStatesSerialRequiredContract, slug: "check-states-serial-required"})
}
