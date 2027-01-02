package api

// 20270102031440 infrastructure-failure: state and issue records include the latest uncharged
// runtime failure on a claim. The entry removes the field for earlier clients, which parse claims
// with a strict schema and already receive the existing failure detail.
const infrastructureFailureContract = 20270102031440

func init() {
	registerEntry(contractEntry{
		id: infrastructureFailureContract, slug: "infrastructure-failure",
		bands: []stateNarrowing{{contract: infrastructureFailureContract, issue: withoutInfrastructureFailure,
			dropped: "the claims' infrastructureFailure"}},
	})
}

func withoutInfrastructureFailure(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(c ClaimView) ClaimView {
		c.InfrastructureFailure = nil
		return c
	})
}
