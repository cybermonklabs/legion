package plan

import (
	"fmt"
	"slices"
	"strings"
)

// CheckBranches carries the branches and optional ci_repo scope of a Verification check.
type CheckBranches struct {
	Check    string
	Branches string
	Repo     string
}

// NonMergingBranch keeps the entry shown to the architect separate from the task's unqualified
// branch, so two spellings of the same branch do not cause a repeat notice.
type NonMergingBranch struct {
	Check, Branch, Entry, Task string
}

func (b NonMergingBranch) Reason() string {
	return fmt.Sprintf("check %s names branch %s, but task %s does not merge by itself.", quoted(b.Check), quoted(b.Entry), quoted(b.Task))
}

// NonMergingCheckBranches finds checks that name branches of tasks that do not merge alone, each
// task's branch as branches holds it (the record's task branch naming). Repository qualifiers and
// ci_repo scopes must match the issue's repository under sameRepo, which accounts for configured
// renames. If the repository is unknown, judge only bare entries of unscoped checks.
func NonMergingCheckBranches(repo string, sameRepo func(string, string) bool, tasks []Task, branches map[string]string, checks []CheckBranches) []NonMergingBranch {
	if len(checks) == 0 || len(tasks) == 0 {
		return nil
	}
	merging := Merging(tasks)
	if len(merging) == len(tasks) {
		return nil
	}
	owners := make(map[string]string, len(tasks)-len(merging))
	for _, task := range tasks {
		if _, merges := slices.BinarySearch(merging, task.ID); !merges && branches[task.ID] != "" {
			owners[branches[task.ID]] = task.ID
		}
	}
	var found []NonMergingBranch
	var seen map[NonMergingBranch]struct{}
	for _, check := range checks {
		if check.Repo != "" && (repo == "" || !sameRepo(check.Repo, repo)) {
			continue
		}
		for entry := range strings.FieldsSeq(check.Branches) {
			branch := entry
			if owner, name, qualified := strings.Cut(entry, ":"); qualified {
				if repo == "" || !sameRepo(owner, repo) {
					continue
				}
				branch = name
			}
			if task, ok := owners[branch]; ok {
				match := NonMergingBranch{Check: check.Check, Branch: branch, Entry: entry, Task: task}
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
