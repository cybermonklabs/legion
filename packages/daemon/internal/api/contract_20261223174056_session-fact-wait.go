package api

// 20261223174056 session-fact-wait: `POST /legion/v1/claims/wait` takes an A2 predicate
// `{"type":"session.fact_recorded","request_id":<uuid>,"state":<state>}` beside
// `work.obligation_opened`, so an architect can wait for a session it requested, such as its
// merger taking its work. The state is starting, running, waiting, failed, ended or exhausted.
// The daemon reads its own session attempt of that request in the wait's run: the wait wakes when
// the request's current attempt holds the state, and for running while that attempt holds its
// receipt and has not ended. Any other predicate gets the invalid-body refusal.
const sessionFactWaitContract = 20261223174056

func init() {
	registerEntry(contractEntry{id: sessionFactWaitContract, slug: "session-fact-wait"})
}
