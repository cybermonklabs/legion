package plan

import (
	"fmt"
	"slices"
	"strings"
)

// CheckBranches is the branches attribute of a Verification check.
type CheckBranches struct {
	Check    string
	Branches string
}

// NonMergingBranch is a check's `branches` entry, as the check writes it, that names the branch of
// Task, a task that does not merge by itself.
type NonMergingBranch struct {
	Check, Branch, Task string
}

func (b NonMergingBranch) Reason() string {
	return fmt.Sprintf("check %s names branch %s, but task %s does not merge by itself.", quoted(b.Check), quoted(b.Branch), quoted(b.Task))
}

// NonMergingCheckBranches compares each entry of checks to the branches of tasks that do not merge
// alone: a bare branch, or one qualified with repo, the issue's repository, compared without case
// as Dispatch compares it. An entry of another repository names no task of the issue; an empty
// repo, a record that names no repository, takes a qualified entry as the issue's.
func NonMergingCheckBranches(issue, repo string, tasks []Task, assigned map[string]string, checks []CheckBranches) []NonMergingBranch {
	if len(checks) == 0 || len(tasks) == 0 {
		return nil
	}
	merging := Merging(tasks)
	if len(merging) == len(tasks) {
		return nil
	}
	owners := make(map[string]string, len(tasks)-len(merging))
	for _, task := range tasks {
		if _, merges := slices.BinarySearch(merging, task.ID); merges {
			continue
		}
		branch := assigned[task.ID]
		if branch == "" {
			branch = TaskBranch(issue, task.ID)
		}
		owners[branch] = task.ID
	}
	var found []NonMergingBranch
	var seen map[NonMergingBranch]struct{}
	for _, check := range checks {
		for entry := range strings.FieldsSeq(check.Branches) {
			branch := entry
			if owner, name, qualified := strings.Cut(entry, ":"); qualified {
				if repo != "" && !strings.EqualFold(owner, repo) {
					continue
				}
				branch = name
			}
			if task, ok := owners[branch]; ok {
				match := NonMergingBranch{Check: check.Check, Branch: entry, Task: task}
				if _, duplicate := seen[match]; duplicate {
					continue
				}
				if seen == nil {
					seen = make(map[NonMergingBranch]struct{})
				}
				seen[match] = struct{}{}
				found = append(found, match)
			}
		}
	}
	return found
}
