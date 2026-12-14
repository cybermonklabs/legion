package api

// 20261211042041 recovery-effects: compact and fresh session share recovery effects across
// their routes and daemon callers; the HTTP responses and refusals are unchanged.
const recoveryEffectsContract = 20261211042041

func init() {
	registerEntry(contractEntry{id: recoveryEffectsContract, slug: "recovery-effects"})
}
