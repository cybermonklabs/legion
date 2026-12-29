package api

// 20261227000337 committed-project-rank: GET /legion/v1/state includes
// admission.rank.revision when Dispatch has supplied a positive revision for its
// committed project order. Older callers keep the existing rank fields alone.
const dispatchEligibilityAndOrderContract = 20261227000337

func init() {
	registerEntry(contractEntry{
		id: dispatchEligibilityAndOrderContract, slug: "committed-project-rank",
		bands: []stateNarrowing{
			{contract: dispatchEligibilityAndOrderContract, state: withoutRankRevision, dropped: "admission.rank.revision"},
		},
	})
}
