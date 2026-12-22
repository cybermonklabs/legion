package api

import "slices"

// 20261221110851 experiment-owner-plan-selection: GET /legion/v1/state and the issue record
// add assignments[].ownerPlanSelected to a default draw after a first step selects an owner's plan.
// The marker is recorded before worker start and survives later generations. The draw and its
// plan field do not change. A pending owner plan is not a selection.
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
