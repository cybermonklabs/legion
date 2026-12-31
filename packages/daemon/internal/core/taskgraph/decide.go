package taskgraph

import (
	"slices"
	"strconv"
)

type ActionKind uint8

const (
	SelectDefault ActionKind = iota + 1
	Launch
	Release
	RequestClose
)

type Action struct {
	Kind    ActionKind
	Task    string
	Attempt string
}

type Issue struct {
	Runnable          bool
	Stopped           bool
	Closed            bool
	Admitted          bool
	Selected          bool
	DefaultBlocked    bool
	TeamRun           string
	Slots             []Slot
	SelectedWork      []TaskSettlement
	AllTasksCancelled bool
}

type TaskSettlement struct {
	Finished  bool
	Cancelled bool
}

type Slot struct {
	Key         string
	Role        string
	TeamRun     string
	Attempt     string
	Ready       bool
	LaunchReady bool
	Cancelled   bool
	Releasing   bool
	// Checking says the slot's claim is the worker of an open production check of the issue. A closed
	// issue keeps such a slot, as it keeps a retro's, until the check closes: the checking session stays
	// live and reachable between looks after its issue closes. While the check is open, an own checking
	// slot whose launch Dispatch readies starts again, as a retro after the close does; Dispatch readies it
	// only for the check's current, unreported attempt.
	Checking bool
	// RetroWorker says the slot's claim is the agent of an open retro after the close of the issue. A closed
	// issue keeps such a slot, and the process its launch runs, until that retro ends: the retro still uses the
	// claim's session, as workflow's close spares the agent of each open retro (keptRetroAgents). Nothing starts
	// the slot again for the retro.
	RetroWorker bool
}

func Decide(issue Issue) []Action {
	if issue.Runnable && issue.Admitted && !issue.Selected && !issue.DefaultBlocked {
		return []Action{{Kind: SelectDefault}}
	}
	var actions []Action
	for _, slot := range issue.Slots {
		own := slot.TeamRun != "" && slot.TeamRun == issue.TeamRun
		if slot.Key == "" || slot.TeamRun != "" && !own {
			continue
		}
		action := Action{Task: slot.Key, Attempt: slot.Attempt}
		retroAfterClose := issue.Closed && slot.Role == "retro"
		checkAfterClose := issue.Closed && slot.Checking
		retroWorkerAfterClose := issue.Closed && slot.RetroWorker
		if slot.Cancelled || slot.Releasing || issue.Stopped || issue.Closed && !retroAfterClose && !checkAfterClose && !retroWorkerAfterClose {
			if own {
				action.Kind = Release
				actions = append(actions, action)
			}
			continue
		}
		launchable := issue.Runnable && issue.Admitted || retroAfterClose && own
		if !launchable && !(checkAfterClose && own) {
			continue
		}
		if slot.Ready && launchable || own && slot.LaunchReady {
			action.Kind = Launch
			actions = append(actions, action)
		}
	}
	if issue.Runnable && issue.Selected && (issue.AllTasksCancelled || selectedWorkFinished(issue.SelectedWork)) {
		actions = append(actions, Action{Kind: RequestClose})
	}
	return actions
}

func selectedWorkFinished(tasks []TaskSettlement) bool {
	finished := false
	for _, task := range tasks {
		if task.Cancelled {
			continue
		}
		if !task.Finished {
			return false
		}
		finished = true
	}
	return finished
}

type Role struct {
	Name     string
	Type     string
	Agent    string
	Model    string
	Together bool
}

type Task struct {
	ID               string
	Role             Role
	Needs            []string
	Attests          []string
	MergeOpeningPull bool
}

func DefaultGraph(roles []Role, ownerAlone, existingPullRequest bool) []Task {
	if ownerAlone {
		roles = []Role{{Name: "implementer", Type: "implementation", Agent: "owner"}, {Name: "acceptance", Agent: "owner"}}
	}
	var tasks []Task
	var needs, group []string
	var implementation string
	lastCheck, acceptance := -1, -1
	ids := make(map[string]int)
	for _, role := range roles {
		if existingPullRequest && (role.Type == "implementation" || role.Type == "planning" ||
			role.Name == "implementer" || role.Name == "planner") {
			continue
		}
		ids[role.Name]++
		id := role.Name
		if ids[role.Name] > 1 {
			id += "-" + strconv.Itoa(ids[role.Name])
		}
		if !role.Together {
			needs, group = group, nil
		}
		task := Task{ID: id, Role: role, Needs: slices.Clone(needs)}
		switch {
		case role.Name == "acceptance":
			acceptance = len(tasks)
		case role.Type == "testing" || role.Type == "review" || role.Type == "reviewing":
			lastCheck = len(tasks)
			if implementation != "" {
				task.Attests = []string{implementation}
			}
		case role.Type == "implementation":
			implementation = id
		}
		group = append(group, id)
		tasks = append(tasks, task)
	}
	if existingPullRequest {
		if acceptance < 0 {
			acceptance = lastCheck
		}
		if acceptance >= 0 {
			tasks[acceptance].MergeOpeningPull = true
		}
	}
	return tasks
}
