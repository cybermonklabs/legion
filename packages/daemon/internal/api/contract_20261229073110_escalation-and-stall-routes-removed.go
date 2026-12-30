package api

// 20261229073110 escalation-and-stall-routes-removed: POST /legion/v1/escalations and
// POST /legion/v1/stall/stopped are unregistered and answer 404. An architect messages its
// parent architect when it owns the remedy and opens a Dispatch ask for a person's decision.
// The stall watchdog keeps its evidence and recovers a stuck tool in the session itself.
const escalationAndStallRoutesRemovedContract = 20261229073110

func init() {
	registerEntry(contractEntry{
		id: escalationAndStallRoutesRemovedContract, slug: "escalation-and-stall-routes-removed",
		removedRoutes: map[string]int{
			"POST /legion/v1/escalations":   escalationAndStallRoutesRemovedContract,
			"POST /legion/v1/stall/stopped": escalationAndStallRoutesRemovedContract,
		},
	})
}
