package api

// 20270102050941 rank-without-an-order: `admission.rank` of `GET /legion/v1/state`, in both views, gains
// `noOrder` (`record.AdmissionRank.NoOrder`): the code and the reason with which Dispatch says that it can
// read no order of the project. It stands beside an order that counts alone, which then comes from the ranks
// of the same answer, and is left out where Dispatch gives an order. `unread` beside an order that counts says
// why the daemon has read no newer one; without one it says why nothing orders the line. A caller below this
// entry is served the state without `noOrder`.
// Why: a daemon goes on while Dispatch can read no order, so whoever reads the line must see what ordered it.
const rankWithoutAnOrderContract = 20270102050941

func init() {
	registerEntry(contractEntry{
		id: rankWithoutAnOrderContract, slug: "rank-without-an-order",
		bands: []stateNarrowing{
			{contract: rankWithoutAnOrderContract, state: withoutRankNoOrder, dropped: "admission.rank.noOrder"},
		},
	})
}

func withoutRankNoOrder(state State) (State, bool) {
	rank := state.Admission.Rank
	if rank == nil || rank.NoOrder == "" {
		return state, false
	}
	cleared := *rank
	cleared.NoOrder = ""
	state.Admission.Rank = &cleared
	return state, true
}
