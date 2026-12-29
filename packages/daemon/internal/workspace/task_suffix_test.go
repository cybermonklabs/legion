package workspace

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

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
