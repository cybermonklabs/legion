package api

// 20270102141322 goal-by-proof: `GET /legion/v1/state?view=goal` takes the header `DPoP` of entry 20270101225900 in
// place of the bearer. The proof names `GET` and the daemon's `/legion/v1/state`, without the query. The daemon then
// answers the goal view of the issue that the architect holds, and needs no `Legion-Claim`. An architect of an issue
// that is no root, or whose goal has ended, gets a state with no issues. The refusals are those of that entry:
// another role gets `403 ARCHITECT_REQUIRED`. The whole state and the observed view still take the bearer alone. A
// daemon below this entry answers `403` to the proof. Why: `dispatch goal` gives a root architect its goal context,
// and the architect holds no bearer.
const goalByProofContract = 20270102141322

func init() {
	registerEntry(contractEntry{id: goalByProofContract, slug: "goal-by-proof"})
}
