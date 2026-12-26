package api

// 20261224030513 escalate-and-stall-alert-removed: the daemon no longer serves
// `POST /legion/v1/escalations` or `POST /legion/v1/stall/stopped`. An architect messages the
// architect of its parent issue itself, or opens a Dispatch ask for a decision only a person can
// make. A root stall watch keeps its evidence in its transcript and log. Earlier contracts' request
// records remain readable. The removal changes no key or value of another route.
const escalateAndStallAlertRemovedContract = 20261224030513

func init() {
	registerEntry(contractEntry{
		id: escalateAndStallAlertRemovedContract, slug: "escalate-and-stall-alert-removed",
		removedRoutes: map[string]int{
			"POST /legion/v1/escalations":   escalateAndStallAlertRemovedContract,
			"POST /legion/v1/stall/stopped": escalateAndStallAlertRemovedContract,
		},
	})
}
