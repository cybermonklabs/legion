package api

import (
	"slices"
	"testing"
)

// A caller at the phase-entry-role entry is served each running task's own phase entry and role
// (TaskView.PhaseEntry, GivenEntry and PhaseEntryRole) and the issue's role where its pair is no
// task's; a caller below it is served neither, is told so, and the state the source answered keeps
// both. The task fixture's issue of several tasks runs tasks b and d at once, each with its own
// entry and role, and its other issue stands at admitted, whose pair is its architect's.
//
// The fault it catches is a band that strips the issue's role alone, which leaves a caller that
// knows no task entry the three keys of each task, or a band that writes its strip through to the
// tasks the source holds.
func TestACallerBelowThePhaseEntryRoleEntryIsServedNoTaskEntries(t *testing.T) {
	t.Parallel()
	const dropped = "the issue's phaseEntryRole and each task's phaseEntry, givenEntry and phaseEntryRole"
	at := entryNumber(phaseEntryRoleContract)
	state := taskStateFixture(t)
	taskKeys := []string{"phaseEntry", "givenEntry", "phaseEntryRole"}
	carried := func(body []byte) (roles map[string]any, tasks map[string][]string) {
		roles, tasks = map[string]any{}, map[string][]string{}
		for key, issue := range issueViews(t, body) {
			if role, present := issue["phaseEntryRole"]; present {
				roles[key] = role
			}
			listed, _ := issue["tasks"].([]any)
			for _, task := range listed {
				view, _ := task.(map[string]any)
				for _, name := range taskKeys {
					if _, present := view[name]; present {
						tasks[key+"/"+view["id"].(string)] = append(tasks[key+"/"+view["id"].(string)], name)
					}
				}
			}
		}
		return roles, tasks
	}

	latest, logs := stateNarrowedStating(t, state, statePodAddr+":41000", podClaims(0), at)
	roles, tasks := carried(latest)
	if roles["LEGION-209"] != "architect" || len(tasks["LEGION-208/b"]) == 0 || len(tasks["LEGION-208/d"]) == 0 {
		t.Fatalf("a caller at %d is served the issues' roles %v and the tasks' entry keys %v, want LEGION-209's architect and the keys of LEGION-208's b and d",
			at, roles, tasks)
	}
	if slices.ContainsFunc(logs, func(line narrowingLine) bool { return line.Dropped == dropped }) {
		t.Errorf("a caller at %d was told the daemon dropped the phase entry roles: %+v", at, logs)
	}

	earlier, logs := stateNarrowedStating(t, state, statePodAddr+":41000", podClaims(0), at-1)
	if roles, tasks := carried(earlier); len(roles) != 0 || len(tasks) != 0 {
		t.Errorf("a caller at %d is served the issues' roles %v and the tasks' entry keys %v, want none", at-1, roles, tasks)
	}
	if !slices.ContainsFunc(logs, func(line narrowingLine) bool { return line.Dropped == dropped }) {
		t.Errorf("a caller at %d was not told the daemon dropped the phase entry roles: %+v", at-1, logs)
	}
	for _, task := range state.Issues["LEGION-208"].Tasks {
		if task.ID == "b" && task.PhaseEntryRole == "" {
			t.Errorf("the strip wrote through to the tasks the source answered: %+v", state.Issues["LEGION-208"].Tasks)
		}
	}
}
