package api

// 20261218082835 no-round-count: the daemon no longer counts review rounds and holds no review
// round cap (INFRA-3570): the role prompts carry what a task that keeps coming back needs. So
// `GET /legion/v1/state` and the issue record no longer carry `rounds` on any worker's phase view
// (`workers.*.rounds`) or on any task's counts (`tasks.*.counts.rounds`), and the settings block
// no longer carries `review_round_cap`, which legion.yaml no longer sets. A caller below this
// entry is served stand-ins where its reader knows the keys: `rounds` 0 on every phase view and
// every task's counts (withRounds), and `review_round_cap` 3, the setting's old default, in the
// settings (withReviewRoundCap); no reader acts on either. The entry ends the typing of
// `review_round_cap` below its own number (endedSettings), which its fixture records as
// `{"key": "review_round_cap", "until": true}` on the state's row. The daemon no longer sends the
// architect a `pr-blocked` notice, nor the architect and the controller a `next-change-count`
// notice.
//
// noRoundCountContract is this entry's id.
const noRoundCountContract = 20261218082835

func init() {
	registerEntry(contractEntry{
		id: noRoundCountContract, slug: "no-round-count",
		standIns:      []standIn{{contract: noRoundCountContract, state: withReviewRoundCap, issue: withRounds}},
		endedSettings: []string{"review_round_cap"},
	})
}
