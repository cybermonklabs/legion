package workspace

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The working copy of each task of an issue is a directory beside the issue's own, named for the
// task's branch without legion/ (`<key>` or `<key>.<part>`), and this package renames a working copy
// it removes to a sibling, its directory and a suffix. A task whose branch were another task's
// branch and that suffix would have its working copy at the other's renamed path, and the removal
// of the other would delete the task's work. So claim.BranchTask takes no such branch, from the
// issue's own branch, a slug's first give or a later give.
func TestNoTaskBranchIsAnotherWithASuffixOfAWorkingCopy(t *testing.T) {
	t.Parallel()
	for name, suffix := range map[string]string{
		"removingSuffix":     removingSuffix,
		"taskCopyLockSuffix": taskCopyLockSuffix,
	} {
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
