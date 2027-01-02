package api

// 20261231190116 tmux-locator-generation: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView.Locator`), and the claim the operator's claim
// routes answer (`api.OperatorClaim.Locator`), gain `locator.tmux.generation`: the generation of
// the claim whose agent the pane's launcher runs (`runtime.TmuxLocator.Generation`). The tmux
// runtime writes it for a role in `acp_roles` alone (runtime/tmux/spawn.go), and reads it back to
// stop that agent through its launcher. The key is left out for every other pane.
//
// Why: a reader of an older contract parses a claim view with a strict schema and refuses the
// whole body for a key it does not name, so a caller whose contract (the one it states, else its
// pod's) is below this entry is served every claim view of both state routes without the key
// (the entry's band, `withoutTmuxLocatorGeneration`). The operator's claim routes answer the
// operator's own `legion` of the same release, which reads the key. The value is a number, which
// no reader enumerates, so the entry adds no enumerated field. `packages/contracts/src/legion-api.ts`
// mirrors the key on the locator's tmux member, optional and a positive integer. No route, no
// request field and no other key or value of any answer moves.
const tmuxLocatorGenerationContract = 20261231190116

func init() {
	registerEntry(contractEntry{
		id: tmuxLocatorGenerationContract, slug: "tmux-locator-generation",
		bands: []stateNarrowing{{
			contract: tmuxLocatorGenerationContract, issue: withoutTmuxLocatorGeneration,
			dropped: "the claim views' locator.tmux.generation",
		}},
	})
}

func withoutTmuxLocatorGeneration(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		if view.Locator == nil || view.Locator.Tmux == nil || view.Locator.Tmux.Generation == 0 {
			return view
		}
		locator := *view.Locator
		pane := *locator.Tmux
		pane.Generation = 0
		locator.Tmux = &pane
		view.Locator = &locator
		return view
	})
}
