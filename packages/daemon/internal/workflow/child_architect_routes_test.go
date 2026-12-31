package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAChildNotRecordedIsToldOnItsRecordedParent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, parent string
	}{
		{"under a child of the root", "LEGION-209"},
		{"under the root", "LEGION-208"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			openTree(t, pool)
			seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Parent: new("LEGION-208"),
				Project: "LEGION", Title: "child", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "V"}, phase.Planning)
			apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))

			apply("unserved-todo", intake.DispatchIssue{Key: "LEGION-210", Seq: 1, Type: "issue.updated", Status: "todo", Title: "unserved", Parent: tc.parent, Rank: "W", ResolvedRepo: "acme/gadgets"})
			if got := issueRecord(t, pool, "LEGION-210"); got != nil {
				t.Fatalf("LEGION-210 recorded as %#v, want none", got)
			}
			notices := outboxOf(t, pool, "notice")
			if len(notices) != 1 || notices[0].issue != tc.parent || notices[0].payload["kind"] != "child-not-recorded" {
				t.Fatalf("notices = %#v, want one child-not-recorded on %s, the child's recorded parent", notices, tc.parent)
			}
		})
	}
}
