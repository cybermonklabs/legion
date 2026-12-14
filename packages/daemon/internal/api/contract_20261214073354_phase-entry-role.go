package api

import "slices"

// 20261214073354 phase-entry-role: each task of an issue's state and record (`tasks[]`) gains
// `phaseEntry`, `givenEntry` and `phaseEntryRole`, the task's own phase entry: the entry the role
// of the task's running step stands on (the entry the start of the step's open run raised, and
// for the owner's acceptance, which the architect works, the architect's own phases row's), the
// entry of that role the step's claim was last given, and that role, the open run's, else the
// step's. Why: the tasks of one issue run at once, each at its own step on its own claim, and the
// daemon sends each step's entry to that step's claim, so one pair per issue cannot say whose it
// is, and a reader names each pair's worker by the task that carries it. The three are absent for
// a task with no running step, for a held task and for every task of a held issue; where
// `phaseEntryRole` is present, either number beside it is absent where it is 0.
//
// The issue gains `phaseEntryRole`, the role its own `phaseEntry` and `givenEntry` are of, where
// that pair is no task's: on an issue with no plan rows, the role of its one running step, and
// the architect at admitted, where no step runs. It is absent where no role works the issue's
// phase, and on an issue whose plan serves its tasks wherever a step runs at the issue's phase:
// there the issue's own pair is its first running step's, kept as it was for a caller before this
// entry, which reads one worker per issue. Where it is present, either number beside it is absent
// where it is 0, as each was before. A caller below this entry is served neither the issue's
// `phaseEntryRole` nor the three keys of any task. No existing field or value is removed.
const phaseEntryRoleContract = 20261214073354

func init() {
	registerEntry(contractEntry{
		id: phaseEntryRoleContract, slug: "phase-entry-role",
		bands: []stateNarrowing{{contract: phaseEntryRoleContract, issue: withoutPhaseEntryRole,
			dropped: "the issue's phaseEntryRole and each task's phaseEntry, givenEntry and phaseEntryRole"}},
	})
}

func withoutPhaseEntryRole(issue Issue) (Issue, bool) {
	changed := issue.PhaseEntryRole != ""
	issue.PhaseEntryRole = ""
	var tasks []TaskView
	for i, task := range issue.Tasks {
		if task.PhaseEntry == 0 && task.GivenEntry == 0 && task.PhaseEntryRole == "" {
			continue
		}
		if tasks == nil {
			tasks = slices.Clone(issue.Tasks)
		}
		tasks[i].PhaseEntry, tasks[i].GivenEntry, tasks[i].PhaseEntryRole = 0, 0, ""
		changed = true
	}
	if tasks != nil {
		issue.Tasks = tasks
	}
	return issue, changed
}
