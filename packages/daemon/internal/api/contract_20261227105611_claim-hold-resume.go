package api

// 20261227105611 claim-hold-resume: the v36 upgrade repair keeps a claim's deliberate stop as a
// claim hold (store.ClaimHold), and no start of a held claim runs while its hold stands. The
// operator's spawn (`POST /legion/v1/operator/claims`), both retry routes
// (`POST /legion/v1/agents/retry`, `POST /legion/v1/operator/claims/{token}/retry`) and the
// operator's deliver (`POST /legion/v1/operator/claims/{token}/deliver`) answer 409 `CLAIM_HELD`,
// naming the hold's class and its conversion, and start nothing.
// `POST /legion/v1/agents/resume` (api.ClaimRequest, a controller grant, 20261125182642's shape)
// and `POST /legion/v1/operator/claims/{token}/resume` (no body, the operator token) come back as
// the consumers of such a hold, each answering its door's ordinary answer. While a project release
// holds, each answers 409 `PROJECT_RELEASED` with api.ProjectReleaseHeldSentence and consumes
// nothing, as 20261221094715 says of a resume. An operator consumes a hold of either class, the
// controller only a `controller` hold; the other way answers 409 `CLAIM_HELD`. A claim with no
// hold answers 409 `CLAIM_NOT_HELD`, and an identity the claim no longer has answers 409
// `HOLD_STALE`; neither starts anything. A resume of a hold an earlier resume consumed answers 409
// `HOLD_CONSUMED`, naming that consumption's actor class, time and ID, and starts nothing. A
// resume whose launch a stop mark refuses (supervise.Claim.StopFenced: the mark the conversion
// kept from a stop made before the upgrade; a `claims stop` on this release writes none)
// consumes the hold and answers its door's ordinary answer with `phaseNotRestarted` naming the
// stop; a launch that fails after the consumption answers a failure that says the hold was
// consumed.
// `POST /legion/v1/agents/suspend`, `POST /legion/v1/operator/claims/{token}/suspend` and
// `POST /legion/v1/operator/claims/{token}/forget-session` stay removed (20261225163407).
const claimHoldResumeContract = 20261227105611

func init() {
	registerEntry(contractEntry{id: claimHoldResumeContract, slug: "claim-hold-resume",
		restoredRoutes: []string{
			"POST /legion/v1/agents/resume",
			"POST /legion/v1/operator/claims/{token}/resume",
		}})
}
