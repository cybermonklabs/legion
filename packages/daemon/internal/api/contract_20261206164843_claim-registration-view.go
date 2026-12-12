package api

// 20261206164843 claim-registration-view: each claim watched for registration gains
// registrationDeadline, launchFailures (including zero) and launchFailureLimit on the state and
// issue record. The timer comes from the live machine and is applied only to the stored
// incarnation it watches; the count comes from that stored claim. Provisioning extends the
// first bound, the first shim hello moves it to the base bound, and pacing and pod-start waits
// carry none of the three keys. No durable registration field changes. A caller below this entry
// receives none of the new keys, because an older strict claim reader rejects unknown keys.
// The TypeScript mirror reads each as optional. No route, request or enumeration changes.
const claimRegistrationViewContract = 20261206164843

func init() {
	registerEntry(contractEntry{
		id: claimRegistrationViewContract, slug: "claim-registration-view",
		bands: []stateNarrowing{{
			contract: claimRegistrationViewContract, issue: withoutRegistrationView,
			dropped: "the claim views' registrationDeadline, launchFailures and launchFailureLimit",
		}},
	})
}

// withoutRegistrationView removes only this entry's optional fields from each claim view.
func withoutRegistrationView(issue Issue) (Issue, bool) {
	return withEachClaimView(issue, func(view ClaimView) ClaimView {
		view.RegistrationDeadline, view.LaunchFailures, view.LaunchFailureLimit = nil, nil, 0
		return view
	})
}
