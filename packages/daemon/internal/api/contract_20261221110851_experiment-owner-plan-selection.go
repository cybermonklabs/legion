package api

import "slices"

// 20261221110851 experiment-owner-plan-selection: GET /legion/v1/state and the issue record
// add assignments[].ownerPlanSelected to a default draw whose current generation selected an
// owner's plan. The draw and its plan field do not change. Comparisons can exclude that row
// from the default group before the issue's first step starts.
const experimentOwnerPlanSelectionContract = 20261221110851

func init() {
	registerEntry(contractEntry{
		id: experimentOwnerPlanSelectionContract, slug: "experiment-owner-plan-selection",
		bands: []stateNarrowing{{
			contract: experimentOwnerPlanSelectionContract, issue: withoutOwnerPlanSelected,
			dropped: "the issues' assignments' ownerPlanSelected",
		}},
	})
}

func withoutOwnerPlanSelected(issue Issue) (Issue, bool) {
	if !slices.ContainsFunc(issue.Assignments, func(row AssignmentView) bool { return row.OwnerPlanSelected }) {
		return issue, false
	}
	issue.Assignments = slices.Clone(issue.Assignments)
	for i := range issue.Assignments {
		issue.Assignments[i].OwnerPlanSelected = false
	}
	return issue, true
}
