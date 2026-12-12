package api

// intakeCoverageGapContract adds unresolved consumer coverage gaps to the daemon state.
const intakeCoverageGapContract = 20261212072952

func init() {
	registerEntry(contractEntry{
		id: intakeCoverageGapContract, slug: "intake-coverage-gap",
		bands: []stateNarrowing{{contract: intakeCoverageGapContract, state: withoutIntakeCoverageGaps, dropped: "the consumers' coverage gaps"}},
	})
}
