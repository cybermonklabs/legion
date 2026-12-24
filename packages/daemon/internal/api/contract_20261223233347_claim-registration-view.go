package api

const claimRegistrationViewContract = 20261223233347

func init() {
	registerEntry(contractEntry{
		id: claimRegistrationViewContract, slug: "claim-registration-view",
		bands: []stateNarrowing{{
			contract: claimRegistrationViewContract, issue: withoutRegistrationView,
			dropped: "the claim views' registrationDeadline, launchFailures and launchFailureLimit",
		}},
	})
}

func withoutRegistrationView(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.RegistrationDeadline, view.LaunchFailures, view.LaunchFailureLimit = nil, nil, 0
		return view
	})
}
