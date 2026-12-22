package api

// 20261222160531 store-unavailable: a request that would start or restart a claim while the
// claim's writes are held after a claim write the store refused (the window a refused write's read
// opens, a probe interval long, supervise.WritesHeld) makes nothing and writes nothing, and is
// answered `503 STORE_UNAVAILABLE` with a `Retry-After` of what is left of that window in whole
// seconds (at least 1), its sentence naming the claim and the request: the caller asks again once
// the window is over. Before this entry the machine took such a request and made its launch at the
// window's end from its own memory, which a second refused write or a restart could lose; now the
// caller owns the launch. The routes and their answers: the operator's spawn (`POST
// /legion/v1/operator/claims`) and retry (`POST /legion/v1/operator/claims/{token}/retry`), the
// controller's `POST /legion/v1/agents/retry`, and `POST /legion/v1/claims/fresh-session` of an
// agent that runs, which stops nothing in the window: each answers 503 where it answered the
// request taken (`200`), its launch to be made at the window's end. A retry that asked for a fresh
// session of an agent that runs nothing has left its recorded session behind before the start
// meets the window, so it keeps its `200` with `phaseNotRestarted` (the claim-start entry).
// `review/assign`, which retries a reviewer that failed on a moved head, answers 503
// `STORE_UNAVAILABLE` with the assignment recorded, as it answers `503 DAEMON_STOPPING` where the
// daemon's stop refused that retry, where it answered the assignment as if the reviewer were
// started again. A caller below this entry is not answered 503 (storeUnavailableBelow), and this
// daemon makes no launch at the window's end for it: each of those starts is answered `500`, the
// failure of an agent action the machine did not take (operationFailure), where before this entry
// it was answered `200`, and `review/assign` answers the assignment's success as before, its
// reviewer not started again. No request or answer shape changes, and no value table widens:
// `STORE_UNAVAILABLE` is an `api.Failure`, which no contract shapes, so the entry's fixture holds no
// row.
const storeUnavailableContract = 20261222160531

func init() {
	registerEntry(contractEntry{id: storeUnavailableContract, slug: "store-unavailable"})
}
