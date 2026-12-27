package api

// 20261221143320 live-launches-complete: the `dispatchCredential` of `GET /legion/v1/state` gains
// `liveLaunchesComplete` (DispatchCredentialView.LiveLaunchesComplete), whether
// `liveLaunchesWithDispatchToken` counts the current generation of every claim;
// sandbox.DispatchTokens says when it can be true while a process a claim let go still holds a
// token. A restarted daemon learns the generations an earlier daemon started only as it reads each
// claim its reconciliation adopted, so until then the count can read lower than the live launches
// that carry a Dispatch token, and a deployment that acts on a zero waits for this to be true. A
// caller whose contract is below this entry is served the credential without the key
// (withoutLiveLaunchesComplete, this entry's band of stateNarrowings), the body its own contract's
// record describes; `packages/contracts/src/legion-api.ts` reads the key as optional. No route,
// request field or enumerated field moves.
const liveLaunchesCompleteContract = 20261221143320

func init() {
	registerEntry(contractEntry{
		id: liveLaunchesCompleteContract, slug: "live-launches-complete",
		bands: []stateNarrowing{
			{contract: liveLaunchesCompleteContract, state: withoutLiveLaunchesComplete,
				dropped: "dispatchCredential.liveLaunchesComplete"},
		},
	})
}

// withoutLiveLaunchesComplete is state whose `dispatchCredential` has no `liveLaunchesComplete`, the
// one key this entry added. The credential is copied, so the state the source answered is left as
// it was; a state without the credential, or whose credential has no such key, is returned as it is.
func withoutLiveLaunchesComplete(state State) (State, bool) {
	if state.DispatchCredential == nil || state.DispatchCredential.LiveLaunchesComplete == nil {
		return state, false
	}
	credential := *state.DispatchCredential
	credential.LiveLaunchesComplete = nil
	state.DispatchCredential = &credential
	return state, true
}
