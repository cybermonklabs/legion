package api

// 20261215015351 suspension-removed: no single agent is suspended or resumed on its own any more,
// and the state no longer reports claims nothing will wake. To stop an issue's work, a person or
// the controller moves the issue to backlog. So the controller's `POST /legion/v1/agents/suspend`
// and `/resume`, and the operator's `POST /legion/v1/operator/claims/{token}/suspend` and
// `/resume`, are removed routes: each answers `410 ROUTE_REMOVED` and changes nothing
// (removedSuspensionRoute). `GET /legion/v1/state` loses `strandedClaims`; a caller below this
// entry, whose reader requires the key, is served `strandedClaims: []` (withStrandedClaimsStandIn).
// No answer serves `operator` or `controller` as `suspendedBy` or `suspensionHeldBy` again, nor
// `claim_stopped` as an issue's `why.state`; the readers of older contracts still admit those
// words, so their domains stay as recorded.
//
// Each entry its release adds from plugin-serving-floor up to this one changes what a session must
// do, so a session whose plugin speaks a contract below this entry is relaunched onto the current
// plugin rather than served (PluginFloor, which names the release's newest entry,
// claim-registration-view). No release carries a plugin at any of those entries.
const suspensionRemovedContract = 20261215015351

func init() {
	registerEntry(contractEntry{
		id: suspensionRemovedContract, slug: "suspension-removed",
		standIns: []standIn{{contract: suspensionRemovedContract, state: withStrandedClaimsStandIn}},
		removedRoutes: map[string]int{
			"POST /legion/v1/agents/suspend":                  suspensionRemovedContract,
			"POST /legion/v1/agents/resume":                   suspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/suspend": suspensionRemovedContract,
			"POST /legion/v1/operator/claims/{token}/resume":  suspensionRemovedContract,
		},
	})
}

// withStrandedClaimsStandIn is the state carrying `strandedClaims: []`, the key this entry took
// off the route, for a reader below it that requires the key. Empty is the one true value: no
// claim is reported as one nothing will wake.
func withStrandedClaimsStandIn(state State) State {
	state.strandedClaimsShown = true
	return state
}
