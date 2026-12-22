package api

import "slices"

// 20261222075010 qualified-needs: tasks in state, issue records and register_plan
// list cross-issue plan task references in qualifiedNeeds. A separate field keeps needs
// usable as local task IDs. The list is empty when there are none and absent below this entry.
const qualifiedNeedsContract = 20261222075010

func init() {
	registerEntry(contractEntry{
		id: qualifiedNeedsContract, slug: "qualified-needs",
		bands: []stateNarrowing{{contract: qualifiedNeedsContract, issue: withoutQualifiedNeeds,
			dropped: "each task's qualifiedNeeds"}},
	})
}

func withoutQualifiedNeeds(issue Issue) (Issue, bool) {
	var tasks []TaskView
	for i := range issue.Tasks {
		if issue.Tasks[i].QualifiedNeeds == nil {
			continue
		}
		if tasks == nil {
			tasks = slices.Clone(issue.Tasks)
		}
		tasks[i].QualifiedNeeds = nil
	}
	if tasks == nil {
		return issue, false
	}
	issue.Tasks = tasks
	return issue, true
}
