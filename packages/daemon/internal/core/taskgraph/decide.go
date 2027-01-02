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
	Return
)

type Action struct {
	Kind    ActionKind
	Task    string
	Attempt string
	Retry   *Retry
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
	FailureRounds     []FailureRound
	FailureAttempts   map[string]FailureAttempt
	CIFailures        map[string][]string
}

type TaskSettlement struct {
	Finished  bool
	Cancelled bool
}

type Slot struct {
	Key                string
	Role               string
	TeamRun            string
	Attempt            string
	Ready              bool
	LaunchReady        bool
	Cancelled          bool
	Releasing          bool
	ContinueAfterClose bool
	// RetroWorker says the slot's claim is the agent of an open retro after the close of the issue. A closed
	// issue keeps such a slot, as it keeps a retro's, and the process its launch runs, until that retro ends:
	// the retro still uses the claim's session, as workflow's close spares the agent of each open retro
	// (keptRetroAgents). Nothing starts the slot again for the retro.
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
		afterClose := issue.Closed && (slot.Role == "retro" || slot.ContinueAfterClose)
		retroWorkerAfterClose := issue.Closed && slot.RetroWorker
		if slot.Cancelled || slot.Releasing || issue.Stopped || issue.Closed && !afterClose && !retroWorkerAfterClose {
			if own {
				action.Kind = Release
				actions = append(actions, action)
			}
			continue
		}
		if !(issue.Runnable && issue.Admitted || afterClose && own) {
			continue
		}
		if own {
			if retry := decideReturn(issue, slot.Attempt); retry != nil {
				action.Kind, action.Retry = Return, retry
				actions = append(actions, action)
				continue
			}
		}
		if slot.Ready || own && slot.LaunchReady {
			action.Kind = Launch
			actions = append(actions, action)
		}
	}
	if issue.Runnable && issue.Selected && !slices.ContainsFunc(actions, func(action Action) bool {
		return action.Kind == Return
	}) && (issue.AllTasksCancelled || selectedWorkFinished(issue.SelectedWork)) {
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
	MergeOf          string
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
		case role.Type == "implementation" || role.Name == "implementer":
			implementation = id
		}
		group = append(group, id)
		tasks = append(tasks, task)
	}
	source := implementation
	if existingPullRequest {
		pullTask := acceptance
		if pullTask < 0 {
			pullTask = lastCheck
		}
		if pullTask >= 0 {
			tasks[pullTask].MergeOpeningPull = true
			source = tasks[pullTask].ID
		}
	}
	if source != "" {
		merge := Task{ID: "merge", Role: Role{Name: "merger"}, MergeOf: source}
		for suffix := 2; slices.ContainsFunc(tasks, func(task Task) bool { return task.ID == merge.ID }); suffix++ {
			merge.ID = "merge-" + strconv.Itoa(suffix)
		}
		if acceptance >= 0 && tasks[acceptance].ID != source {
			merge.Needs = []string{tasks[acceptance].ID}
		}
		tasks = append(tasks, merge)
	}
	return tasks
}

type FailureRound struct {
	ID         string
	Members    []string
	Failed     []string
	Reports    []string
	Released   []string
	Superseded bool
}

type FailureAttempt struct {
	Receipt       string
	Decision      string
	Selected      string
	Current       bool
	Delivered     bool
	Excused       bool
	ReturnHeld    bool
	LeftHead      bool
	Failed        []string
	InputsChanged bool
}

type Retry struct {
	Round    string
	Findings []string
	CI       []string
}

func decideReturn(issue Issue, id string) *Retry {
	attempt := issue.FailureAttempts[id]
	if !attempt.Current || attempt.Delivered || attempt.ReturnHeld || attempt.InputsChanged || attempt.Receipt == "" {
		return nil
	}
	retry := Retry{CI: issue.CIFailures[id]}
	for _, round := range issue.FailureRounds {
		if round.Superseded || !slices.Contains(round.Failed, id) {
			continue
		}
		retry.Round = round.ID
		for _, member := range round.Members {
			result, exists := issue.FailureAttempts[member]
			if !exists || !roundMemberSettled(round, member, result) {
				if len(retry.CI) == 0 {
					return nil
				}
			}
			if result.Decision == "fail" && slices.Contains(result.Failed, id) &&
				slices.Contains(round.Reports, result.Receipt) && !slices.Contains(retry.Findings, result.Receipt) {
				retry.Findings = append(retry.Findings, result.Receipt)
			}
		}
		break
	}
	if retry.Round == "" || len(retry.Findings) == 0 && len(retry.CI) == 0 {
		return nil
	}
	slices.Sort(retry.Findings)
	return &retry
}

func roundMemberSettled(round FailureRound, id string, attempt FailureAttempt) bool {
	if attempt.Excused {
		return true
	}
	if slices.Contains(round.Released, id) && (attempt.Receipt == "" || attempt.Decision == "waiting") {
		return slices.Contains(round.Members, attempt.Selected) && !slices.Contains(round.Released, attempt.Selected)
	}
	return attempt.Receipt != "" && (attempt.Decision != "waiting" || attempt.LeftHead) &&
		slices.Contains(round.Reports, attempt.Receipt)
}
