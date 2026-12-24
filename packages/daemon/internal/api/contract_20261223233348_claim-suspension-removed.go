package api

const claimSuspensionRemovedContract = 20261223233348

func init() {
	registerEntry(contractEntry{
		id: claimSuspensionRemovedContract, slug: "claim-suspension-removed",
		removedRoutes: map[string]int{
			"POST /legion/v1/agents/suspend":                         claimSuspensionRemovedContract,
			"POST /legion/v1/agents/resume":                          claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/suspend":        claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/resume":         claimSuspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/forget-session": claimSuspensionRemovedContract,
		},
	})
}
