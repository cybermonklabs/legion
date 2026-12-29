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
	Retry
	NotifyCI
)

type Action struct {
	Kind    ActionKind
	Task    string
	Attempt string
	Return  *ReturnBasis
	Take    bool
	Notice  *CINotice
	Role    string
}

type Issue struct {
	Runnable          bool
	Stopped           bool
	Closed            bool
	ReturnAttempts    []ReturnAttempt
	FailureRounds     []FailureRound
	FailedCI          []string
	LiveCI            []string
	CINotices         []CINotice
	MergeOrRetroHolds bool
	Admitted          bool
	Approved          bool
	Selected          bool
	DefaultBlocked    bool
	TeamRun           string
	Slots             []Slot
	Attempts          map[string]AttemptState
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
	Type        string
	TeamRun     string
	Attempt     string
	Ready       bool
	LaunchReady bool
	Cancelled   bool
	Releasing   bool
	Waiting     bool
	LaunchOnly  bool
	Scheduling  *Scheduling
}

func Decide(issue Issue) []Action {
	if issue.Runnable && issue.Admitted && !issue.Selected && !issue.DefaultBlocked {
		return []Action{{Kind: SelectDefault}}
	}
	var actions []Action
	returns := failureReturns(issue.ReturnAttempts, issue.FailureRounds)
	for _, slot := range issue.Slots {
		own := slot.TeamRun != "" && slot.TeamRun == issue.TeamRun
		if slot.Key == "" || slot.TeamRun != "" && !own {
			continue
		}
		action := Action{Task: slot.Key, Attempt: slot.Attempt}
		retroAfterClose := issue.Closed && slot.Role == "retro"
		if slot.Cancelled || slot.Releasing || issue.Stopped || issue.Closed && !retroAfterClose {
			if own {
				action.Kind = Release
				actions = append(actions, action)
			}
			continue
		}
		if !(issue.Runnable && issue.Admitted || retroAfterClose && own) {
			continue
		}
		if own && slices.Contains(issue.LiveCI, slot.Attempt) {
			actions = append(actions, Action{Kind: NotifyCI, Task: slot.Key, Attempt: slot.Attempt})
		}
		if own {
			pending, found := returns[slot.Attempt]
			if slices.Contains(issue.FailedCI, slot.Attempt) && (pending == nil || !pending.CI) {
				pending, found = &ReturnBasis{CI: true}, true
			}
			if found {
				if pending != nil && issue.Runnable && issue.Admitted {
					action.Kind, action.Return = Retry, pending
					actions = append(actions, action)
				}
				continue
			}
		}
		take, launch := slotReady(issue, slot)
		take = take && !slot.LaunchOnly
		if take || own && launch {
			action.Kind = Launch
			action.Take = slot.Scheduling != nil && take
			actions = append(actions, action)
		}
	}
	actions = append(actions, issueCINotices(issue)...)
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
