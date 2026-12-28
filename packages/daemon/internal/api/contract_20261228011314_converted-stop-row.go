package api

// 20261228011314 converted-stop-row: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView.ConvertedStopRow`), and the claim the operator's
// claim routes answer (`api.OperatorClaim.ConvertedStopRow`, `GET /legion/v1/operator/claims` and
// each action's answer), gain `convertedStopRow`: the outbox row of the `legion claims stop` the
// upgrade repair's conversion carried onto the claim (supervise.Claim.StoppedStartRow), served
// while that stop fences the claim (supervise.Claim.StopFenced) and absent otherwise. Only the
// conversion writes the row above zero (store.restoreStopMarks); a native `legion claims stop`
// writes none, so the key names a stop the conversion carried. The claim's `state` keeps its
// meaning: a fenced claim still reads `queued`.
//
// Why: the fenced claim read `queued` with nothing beside it, as a claim no stop reached does, so
// the operator could not tell from `legion claims list`, its one-issue read or the state answer
// that a stop holds the claim, nor which stop; only a refused deliver's 409 named the row. A
// reader of an older contract parses a claim view with a strict schema and refuses the whole body
// for a key it does not name, so a caller whose contract (the one it states, else its pod's) is
// below this entry is served every claim view of both state routes without the key (the entry's
// band, `withoutConvertedStopRow`). The operator's claim routes answer the operator's own `legion`
// of the same release, which reads the key. The value is a positive outbox row, which no reader
// enumerates, so the entry adds no enumerated field. `packages/contracts/src/legion-api.ts` mirrors
// the key on the claim view and on the operator's claim, optional and a positive integer. No
// route, no request field and no other key or value of any answer moves.
const convertedStopRowContract = 20261228011314

func init() {
	registerEntry(contractEntry{
		id: convertedStopRowContract, slug: "converted-stop-row",
		bands: []stateNarrowing{{
			contract: convertedStopRowContract, issue: withoutConvertedStopRow,
			dropped: "the claim views' convertedStopRow",
		}},
	})
}

func withoutConvertedStopRow(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.ConvertedStopRow = 0
		return view
	})
}
