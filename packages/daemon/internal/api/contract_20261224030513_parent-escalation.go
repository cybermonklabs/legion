package api

// `POST /legion/v1/escalations` answers 202 when it queues the escalation for the architect of the
// parent issue that Dispatch names, because the notice is delivered later. `POST
// /legion/v1/stall/stopped` is removed: a root stall watch keeps local evidence instead of sending
// a daemon alert.
const parentEscalationContract = 20261224030513

func init() {
	registerEntry(contractEntry{
		id: parentEscalationContract, slug: "parent-escalation",
		removedRoutes: map[string]int{"POST /legion/v1/stall/stopped": parentEscalationContract},
	})
}
