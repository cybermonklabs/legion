package api

// 20261218222518 intake-coverage-gap: adds the consumers' coverage gaps to the daemon state: each
// consumer's oldest unresolved gap (`coverageGap`) and its gap that closed as given up most
// recently, for a day after it closed (`givenUpGap`). It also adds `intakeGiveUps.repairs`, each
// consumer's count of the open give-ups a coverage repair made, which `newest` lists beside the
// stream's and which `consumers` does not count.
const intakeCoverageGapContract = 20261218222518

func init() {
	registerEntry(contractEntry{
		id: intakeCoverageGapContract, slug: "intake-coverage-gap",
		bands: []stateNarrowing{
			{contract: intakeCoverageGapContract, state: withoutIntakeCoverageGaps, dropped: "the consumers' coverage gaps"},
			{contract: intakeCoverageGapContract, state: withoutIntakeRepairGiveUps, dropped: "intakeGiveUps.repairs"},
		},
	})
}
