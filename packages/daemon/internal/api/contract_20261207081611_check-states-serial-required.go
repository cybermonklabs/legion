package api

// 20261207081611 check-states-serial-required: POST /legion/v1/handoff/complete refuses a tester's
// new completion of testing whose test record carries no check_states_serial with 409
// CHECK_STATES_SERIAL_REQUIRED, on every plugin contract. A serial of 0 is taken. A completion the
// release before recorded, sent again naming the same record, is answered 409
// HANDOFF_ALREADY_RECORDED instead. Neither answer records anything. This entry adds no table row.
func init() {
	registerEntry(contractEntry{id: 20261207081611, slug: "check-states-serial-required"})
}
