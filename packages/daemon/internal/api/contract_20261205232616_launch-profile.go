package api

// 20261205232616 launch-profile: every claim view of `GET /legion/v1/state` and of `GET
// /legion/v1/issues/{key}/record` (`api.ClaimView`), and the claim the operator's claim routes
// answer (`api.OperatorClaim`), gain `launchProfile`: the role profile the claim's latest launch
// ran, `legacy` or `rebuilt` (supervise.Claim.LaunchProfile), as the claim_launches row of the
// highest generation that holds one names it, which the store writes in the statement that adds
// the row and never changes after (store migration 20261205230000_launch_profile). It is absent
// where that row names none, a launch of a release before the profile, or the claim has no launch
// recorded. Why: a reader places each session on the role catalog it was started on,
// whatever the project's setting is at the read, and the runs of a root architect and of the
// controller have no step record that names it (a step's record names its agent's launch profile
// on Dispatch, record.StepRecord.Profile). The controller's claim is on no claim view of the
// state, so the operator's claim routes are where its launch's profile is read. A caller whose
// contract (the one it states, else its pod's) is below this entry is served each claim view
// without `launchProfile` on both state routes (the entry's band, `withoutLaunchProfile`), since a
// reader of an older contract parses the issue with a strict schema and would refuse the whole
// body for a key it does not name. The operator routes answer the operator's own `legion` of the
// same release, which reads the key. The value is the profile's word, which no reader enumerates,
// so the entry adds no enumerated field. `packages/contracts/src/legion-api.ts` mirrors the key on
// both claim schemas, optional, a non-empty string. No route, no request and no other key or value
// of any answer moves.
//
// launchProfileContract is this entry's id, never a contract number: each build numbers the entry
// by its place in main's merge order (entryNumber), and every row below names the entry by this
// constant, so no line moves when another entry merges before it.
const launchProfileContract = 20261205232616

func init() {
	registerEntry(contractEntry{
		id: launchProfileContract, slug: "launch-profile",
		bands: []stateNarrowing{
			{contract: launchProfileContract, issue: withoutLaunchProfile, dropped: "the claim views' launchProfile"},
		},
	})
}

// withoutLaunchProfile is issue with no claim view carrying `launchProfile`, the one key
// launchProfileContract added to the state's routes; nothing else of that contract is on them.
func withoutLaunchProfile(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.LaunchProfile = ""
		return view
	})
}
