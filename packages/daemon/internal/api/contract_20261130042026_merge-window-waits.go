package api

import (
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// 20261130042026 merge-window-waits: dispatch://INFRA-6597 -- the whole state of
// `GET /legion/v1/state` gains `mergeWaits` and `mergeWaitsUnread` (State.MergeWaits and
// State.MergeWaitsUnread): the merge window's receipt of each open issue of the project that holds
// a merge_after link or has a receipt, as Dispatch reads them
// (`GET /api/v1/projects/{key}/merge-window/issue-waits`, dispatch.HTTPClient.ProjectMergeWaits),
// or why the state carries none. Each entry of `mergeWaits` is `{issue, state, unknown?, repo?,
// headSha?, checkRunId?, receiptSeq?, postedAt?, waits, inheritedRank}` (IssueMergeWaitsView):
// `state` is `current` or `unknown`, `unknown` why an unknown one is unknown, `waits` each
// `{predecessor, reason}`, never null and empty for an unknown receipt, and `inheritedRank`
// `{ranks, lentBy}` or null. The route reads them once per whole state, after its snapshot commits,
// bounded to two seconds inside its own bound and released with its request (stateRoute,
// mergeWaitsOf), and makes no read for a caller below this entry, who is served neither key.
// A read that answered writes `mergeWaits`, `[]` for a project with no such issue,
// and no `mergeWaitsUnread`; a read that did not — no Dispatch client, a read past its bound, or
// Dispatch's refusal or failure — writes `mergeWaitsUnread`, why, and no `mergeWaits`, so a reader
// never takes a read that failed for issues that wait on nothing. The observed view
// (`?view=observed`) and `GET /legion/v1/issues/{key}/record` make no such read and carry neither
// key. Why: the waits are the merge window's display of what an issue waits on before it merges,
// which the daemon shows its operator and makes no decision on. A caller whose contract (the one it
// states, else its pod's) is below this entry is served the state without either key (the entry's
// band, withoutMergeWindowWaits), since a reader of an older contract parses the state with a
// strict schema and would refuse the whole body for a key it does not name. The entry adds one
// enumerated field, `mergeWaits.*.state`, its two words recorded whole at this entry, so no value of
// it is served down. `packages/contracts/src/legion-api.ts` mirrors both keys on
// LegionStateResponse, optional, with `state` a `z.enum` of the two words and every reason a string.
// No route, no request and no other key or value of any answer moves.
//
// mergeWindowWaitsContract is this entry's id, never a contract number: each build numbers the
// entry by its place in main's merge order (entryNumber), and every row below names the entry by
// this constant, so no line moves when another entry merges before it.
const mergeWindowWaitsContract = 20261130042026

func init() {
	registerEntry(contractEntry{
		id: mergeWindowWaitsContract, slug: "merge-window-waits",
		bands: []stateNarrowing{
			{contract: mergeWindowWaitsContract, state: withoutMergeWindowWaits, dropped: "mergeWaits and mergeWaitsUnread"},
		},
		enumeratedFields: []EnumeratedField{
			// `state` of each issue's receipt (IssueMergeWaitsView.State, dispatch.MergeWaitsCurrent
			// and dispatch.MergeWaitsUnknown). It arrived with the key, which is served down whole
			// below this entry (withoutMergeWindowWaits), so no value of it is held back.
			{Answer: AnswerState, KeyPath: "mergeWaits.*.state", Values: mergeWaitsStates},
		},
	})
}

// mergeWaitsStates is every value of an issue's `mergeWaits.*.state`, the two states the client
// reads (dispatch's ProjectMergeWaits refuses a body naming another), recorded at
// mergeWindowWaitsContract, the entry the field arrived at whole.
var mergeWaitsStates = valuesFrom(mergeWindowWaitsContract, dispatch.MergeWaitsCurrent, dispatch.MergeWaitsUnknown)

// withoutMergeWindowWaits is state with neither `mergeWaits` nor `mergeWaitsUnread`, which is what a
// caller below mergeWindowWaitsContract is served. Each is absent on the wire where it is empty —
// a nil list writes no key (`omitzero`) and an empty reason none (`omitempty`) — so clearing both
// leaves both off the body, and the band reports a move where either was set. The state the source
// answered is left as it was.
func withoutMergeWindowWaits(state State) (State, bool) {
	moved := state.MergeWaits != nil || state.MergeWaitsUnread != ""
	state.MergeWaits, state.MergeWaitsUnread = nil, ""
	return state, moved
}
