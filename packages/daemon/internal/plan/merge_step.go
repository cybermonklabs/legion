package plan

import "slices"

// MergeTask is a task of an issue's plan in force as the merge step reads it (MergeStep): its id,
// its needs, its `merges`, and whether it is finished, done or passed at its end or out of the
// workflow.
type MergeTask struct {
	ID       string
	PartOf   string
	Needs    []string
	Merges   bool
	Finished bool
}

// MergeState is the tasks of one issue's plan in force, in any order.
type MergeState struct {
	Tasks []MergeTask
}

// TaskMerged is the event of the merge step: the own pull request of Task merged.
type TaskMerged struct {
	Task string
}

// MergeEffects is what a merge does beside the next state it gives.
type MergeEffects struct {
	// Takes says the merged task is one whose work merges by itself (Merging), so the merge
	// ends it. The merge of any other task's pull request ends nothing.
	Takes bool
	// Last says every other task was finished, so the issue's close takes this merge: the holds
	// of its pull requests, its merge snapshot and its move into verifying or done. An earlier
	// merge ends its own task, and the issue goes on.
	Last bool
	// Closes is each task, in id order, whose open pull request the merge closes: each task the
	// merged task needs, directly or through other tasks, whose work reached the default branch
	// in this merge.
	Closes []string
}

// Merging is the tasks of s whose work merges by itself, in id order (Merging).
func (s MergeState) Merging() []string {
	tasks := make([]Task, len(s.Tasks))
	for i, task := range s.Tasks {
		tasks[i] = Task{ID: task.ID, PartOf: task.PartOf, Needs: task.Needs, Merges: task.Merges}
	}
	return Merging(tasks)
}

// LastMerge is the task of s whose merge an issue-wide read takes as the issue's merge: the
// unfinished task that merges where one alone is, and the last in id order of several. Where
// every task that merges is finished it is the last of them in id order, and none where no task
// merges. A task's merge leaves this answer only once it finished, so the one merge the issue's
// close waits for is always the one this names.
func (s MergeState) LastMerge() (string, bool) {
	merging := s.Merging()
	if len(merging) == 0 {
		return "", false
	}
	for _, id := range slices.Backward(merging) {
		if at := slices.IndexFunc(s.Tasks, func(task MergeTask) bool { return task.ID == id }); !s.Tasks[at].Finished {
			return id, true
		}
	}
	return merging[len(merging)-1], true
}

// MergeStep is the merge of the own pull request of one task of an issue's plan (e): where that
// task merges by itself, the next state holds it finished, and the merge closes the pull request
// of each task it needs and is the issue's last where every other task was finished. A merge of a
// task that does not merge by itself, or that s does not hold, changes nothing.
func MergeStep(s MergeState, e TaskMerged) (MergeState, MergeEffects) {
	at := slices.IndexFunc(s.Tasks, func(task MergeTask) bool { return task.ID == e.Task })
	if at < 0 || !slices.Contains(s.Merging(), e.Task) {
		return s, MergeEffects{}
	}
	next := MergeState{Tasks: slices.Clone(s.Tasks)}
	next.Tasks[at].Finished = true
	last := !slices.ContainsFunc(s.Tasks, func(task MergeTask) bool { return task.ID != e.Task && !task.Finished })
	return next, MergeEffects{Takes: true, Last: last, Closes: s.neededBy(e.Task)}
}

// neededBy is each task of s that task needs, directly or through other tasks, in id order.
func (s MergeState) neededBy(task string) []string {
	needs := make(map[string][]string, len(s.Tasks))
	for _, t := range s.Tasks {
		needs[t.ID] = t.Needs
	}
	seen := map[string]bool{}
	next := slices.Clone(needs[task])
	for len(next) > 0 {
		id := next[len(next)-1]
		next = next[:len(next)-1]
		if seen[id] || id == task {
			continue
		}
		seen[id] = true
		next = append(next, needs[id]...)
	}
	closes := make([]string, 0, len(seen))
	for id := range seen {
		closes = append(closes, id)
	}
	slices.Sort(closes)
	return closes
}
