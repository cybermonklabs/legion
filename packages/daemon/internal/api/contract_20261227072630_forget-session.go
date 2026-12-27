package api

// 20261227072630 forget-session: `POST /legion/v1/claims/forget-session` (ForgetSessionRequest: a controller
// grant, a claim token and the session the caller expects the claim to record) leaves the recorded session of an
// agent that runs nothing behind and starts nothing. It answers `{"claim", "forgottenSession",
// "handoverSuppressed": true}` once that is stored, and the same to a request asked again. A claim it does not
// take answers 409 FORGET_REFUSED, one that is not settled 409 CLAIM_UNSETTLED, a write the store did not take 500
// FORGET_FAILED with nothing changed, and one the store does not say it took 500 FORGET_UNCONFIRMED, whose request
// is sent again until it answers the receipt. From then on no registration of the claim names that session in
// `replaces`, so no plugin asks Envoy to forward its unread messages to the session that takes its place.
// `claims/fresh-session` always starts the agent and keeps the handover. A daemon before this entry has no such
// route and answers 404, so a caller never gets a start in its place.
const forgetSessionContract = 20261227072630

// AnswerForgetSession is the answer of `POST /legion/v1/claims/forget-session` (ForgetSessionResponse).
const AnswerForgetSession AnswerID = "forget-session"

func init() {
	registerEntry(contractEntry{
		id: forgetSessionContract, slug: "forget-session",
		answers: []Answer{
			{ID: AnswerForgetSession, Routes: []string{"POST /legion/v1/claims/forget-session"}, Since: forgetSessionContract},
		},
		identityAnswers: []AnswerID{AnswerForgetSession},
	})
}
