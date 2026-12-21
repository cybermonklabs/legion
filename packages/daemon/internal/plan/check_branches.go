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

type NonMergingBranch struct {
	Check, Branch, Task string
}

func (b NonMergingBranch) Reason() string {
	return fmt.Sprintf("check %s names branch %s, but task %s does not merge by itself.", quoted(b.Check), quoted(b.Branch), quoted(b.Task))
}

// NonMergingCheckBranches compares unqualified entries to the branches of tasks that do not merge alone.
func NonMergingCheckBranches(issue string, tasks []Task, assigned map[string]string, checks []CheckBranches) []NonMergingBranch {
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
		for branch := range strings.FieldsSeq(check.Branches) {
			if branch == "default" || strings.ContainsRune(branch, ':') {
				continue
			}
			if task, ok := owners[branch]; ok {
				match := NonMergingBranch{Check: check.Check, Branch: branch, Task: task}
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
