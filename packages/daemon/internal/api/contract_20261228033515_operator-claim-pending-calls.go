package api

// 20261228033515 operator-claim-pending-calls: each claim of the operator's claims list
// (`GET /legion/v1/operator/claims`, `api.OperatorClaims`, so also its `token=` and `issue=`
// reads and its pages) gains `pendingCalls`, absent where there is none: each external call that
// the v36 upgrade conversion found uncertain and that no sweep has settled yet
// (store.EffectReconciliation, `effect_reconciliations` with state `pending`), oldest first, that
// names the claim or names the claim's issue and no claim, as a release teardown of the issue's
// pod does. Each carries `id`, `operation` (the conversion's word for the call), `incarnation`
// and `podUid` where the row names one, `reason`, the sentence the latest sweep kept it pending
// with (`teardown target unknown: ...` for a teardown whose target is not verified), and `since`,
// when the conversion wrote it. Why: a call the old executor may have sent settles only on
// evidence, and while it stays pending no second spawn of the claim runs and no replacement pod of
// the issue starts, so an operator reads here why a claim does not launch; no route settles a
// call. The operator routes answer the operator's own `legion` of the same release, which reads
// the key and prints each call under its claim in `legion claims list`, so the entry narrows no
// answer for an older caller and adds no enumerated field. `packages/contracts/src/legion-api.ts`
// mirrors the key on the operator claim schema, optional. No route, no request and no other key
// or value of any answer moves.
const operatorClaimPendingCallsContract = 20261228033515

func init() {
	registerEntry(contractEntry{id: operatorClaimPendingCallsContract, slug: "operator-claim-pending-calls"})
}
