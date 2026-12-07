package workspace

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// besideWorkingCopies is each suffix constant of this package that it puts on the directory of a
// working copy, whose siblings are the working copies of the other tasks of its issue, by name.
var besideWorkingCopies = map[string]string{
	// Remove renames a working copy aside to its directory and this suffix (removingPath).
	"removingSuffix": removingSuffix,
	// The file whose flock is a task's working copy's lock, beside it (lockTaskCopy).
	"taskCopyLockSuffix": taskCopyLockSuffix,
	// A review clone is made in a temporary sibling of its directory and this suffix
	// (makeReviewClone), beside the review clones of the other tasks of its issue.
	"reviewStagingSuffix": reviewStagingSuffix,
}

// The working copy of each task of an issue is a directory beside the issue's own, named for the
// task's branch without legion/ (`<key>` or `<key>.<part>`), and this package renames a working copy
// it removes to a sibling, its directory and a suffix. A task whose branch were another task's
// branch and that suffix would have its working copy at the other's renamed path, and the removal
// of the other would delete the task's work. A task with several needs will join them on a branch
// of its own beside its branch, its branch and claim.JoinBranchSuffix, a name reserved though no
// release makes that branch yet, and a task whose branch were that join branch would then work on
// the other's join. So claim.BranchTask takes no such branch, from the issue's own branch, a
// slug's first give or a later give. The join suffix is read from claim, its one source.
func TestNoTaskBranchIsAnotherWithASuffixOfAWorkingCopy(t *testing.T) {
	t.Parallel()
	checked := map[string]string{"claim.JoinBranchSuffix": claim.JoinBranchSuffix}
	for name, suffix := range besideWorkingCopies {
		checked[name] = suffix
	}
	for name, suffix := range checked {
		if part := strings.TrimPrefix(suffix, "."); claim.IsTaskSlug(part) {
			t.Errorf("claim.IsTaskSlug takes %q, which %s puts beside a task's branch or working copy", part, name)
		}
		for _, branch := range []string{claim.IssueBranch("ACME-1"), claim.TaskBranch("ACME-1", "d"), claim.TaskBranchOfGive("ACME-1", "d", 2)} {
			if _, part, ok := claim.BranchTask(branch + suffix); ok {
				t.Errorf("claim.BranchTask takes %q (task part %q), which is %s with the suffix %s", branch+suffix, part, branch, name)
			}
		}
	}
}
