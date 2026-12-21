package plan

import (
	"fmt"
	"slices"
	"strings"
)

// CheckBranches carries the numbered version, branches and optional ci_repo scope of a Verification check.
type CheckBranches struct {
	Check    string
	Branches string
	Repo     string
	Version  int
}

// NonMergingBranch keeps the entry shown to the architect separate from the task's unqualified
// branch, so two spellings of the same branch do not cause a repeat notice.
type NonMergingBranch struct {
	Check, Branch, Entry, Task string
	Version                    int
}

func (b NonMergingBranch) Reason(includeVersion bool) string {
	const reason = "check %s names branch %s, but task %s does not merge by itself."
	check, entry, task := quoted(b.Check), quoted(b.Entry), quoted(b.Task)
	if includeVersion {
		return fmt.Sprintf("version %d: "+reason, b.Version, check, entry, task)
	}
	return fmt.Sprintf(reason, check, entry, task)
}

// NonMergingCheckBranches finds checks that name branches of tasks that do not merge alone.
// Repository qualifiers and ci_repo scopes must match the issue's repository under sameRepo,
// which accounts for configured renames. If the repository is unknown, judge only bare entries
// of unscoped checks.
func NonMergingCheckBranches(issue, repo string, sameRepo func(string, string) bool, tasks []Task, assigned map[string]string, checks []CheckBranches) []NonMergingBranch {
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
				match := NonMergingBranch{Check: check.Check, Branch: branch, Entry: entry, Task: task, Version: check.Version}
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
