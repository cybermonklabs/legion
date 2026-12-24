package api

// A root stall watch keeps local evidence. A held escalation supplies its call ID so retrying that call cannot send a second notice.
const stallAlertRetiredContract = 20261224030513

func init() {
	registerEntry(contractEntry{
		id: stallAlertRetiredContract, slug: "stall-alert-retired",
		removedRoutes: map[string]int{"POST /legion/v1/stall/stopped": stallAlertRetiredContract},
	})
}
