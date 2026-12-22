package api

// The full project state counts operator notices not yet accepted by the listener.
const operatorNoticesPendingContract = 20261222115741

func init() {
	registerEntry(contractEntry{id: operatorNoticesPendingContract, slug: "operator-notices-pending", bands: []stateNarrowing{
		{contract: operatorNoticesPendingContract, state: withoutOperatorNoticesPending, dropped: "operatorNoticesPending"},
	}})
}

func withoutOperatorNoticesPending(state State) (State, bool) {
	state.OperatorNoticesPending = nil
	return state, true
}
