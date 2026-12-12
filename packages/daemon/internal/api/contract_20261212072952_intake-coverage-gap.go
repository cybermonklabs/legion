package api

// intakeCoverageGapContract adds the consumers' coverage gaps to the daemon state: each consumer's
// oldest unresolved gap (`coverageGap`) and its gap that closed as given up most recently, for a
// day after it closed (`givenUpGap`).
const intakeCoverageGapContract = 20261212072952

func init() {
	registerEntry(contractEntry{
		id: intakeCoverageGapContract, slug: "intake-coverage-gap",
		bands: []stateNarrowing{{contract: intakeCoverageGapContract, state: withoutIntakeCoverageGaps, dropped: "the consumers' coverage gaps"}},
	})
}
