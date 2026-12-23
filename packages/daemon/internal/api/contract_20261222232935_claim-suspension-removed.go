package api

const claimSuspensionRemovedContract = 20261222232935

func init() {
	registerEntry(contractEntry{
		id: claimSuspensionRemovedContract, slug: "claim-suspension-removed",
		standIns: []standIn{{contract: claimSuspensionRemovedContract, state: withStrandedClaimsStandIn}},
		removedRoutes: map[string]int{
			"POST /legion/v1/agents/suspend":                         claimSuspensionRemovedContract,
			"POST /legion/v1/agents/resume":                          claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/suspend":        claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/resume":         claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/forget-session": claimSuspensionRemovedContract,
		},
	})
}

func withStrandedClaimsStandIn(state State) State {
	state.strandedClaimsShown = true
	return state
}
