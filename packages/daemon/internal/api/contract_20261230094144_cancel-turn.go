package api

// 20261230094144 cancel-turn: POST /legion/v1/claims/cancel-turn lets the controller cancel the turn
// of an agent whose program the launcher of its pod runs. The request names the turn. Without one it
// gets TURN_REQUIRED (400), whose text names the turn that runs. The answer says whether that turn was
// cancelled. For such an agent POST /legion/v1/claims/compact now compacts through the launcher, on
// each agent program that takes the order, where it answered CLAIM_NOT_ON_OMP (409). An order that the
// launcher does not take gets ORDER_NOT_TAKEN (409), and one whose answer did not come gets
// ORDER_OUTCOME_NOT_KNOWN (409). Existing answers keep their shape.
const cancelTurnContract = 20261230094144

func init() {
	registerEntry(contractEntry{
		id: cancelTurnContract, slug: "cancel-turn",
		answers:         []Answer{{ID: AnswerCancelTurn, Routes: []string{"POST " + cancelTurnPath}, Since: cancelTurnContract}},
		identityAnswers: []AnswerID{AnswerCancelTurn},
	})
}
