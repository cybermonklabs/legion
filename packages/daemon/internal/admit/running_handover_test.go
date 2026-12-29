package admit

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAPersonsTodoOnARunningHandedOverRootDoesNotPromoteItAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 4)

	const root = "LEGION-300"
	putIssue(t, pool, record.Issue{Key: root, Tree: root, Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: "a carried root that ran", Phase: phase.Merging,
		Generation: 2, Status: "todo", Rank: "A", HandedOver: true})
	seedLifecycle(t, pool, root)
	seedMirror(t, pool, root, "todo")

	assertWaiting(t, pool, nil)
	tick(t, pool, admission, "tick")

	if running := issue(t, pool, root); running.Phase != phase.Merging {
		t.Fatalf("%s stands in %s after the pass, want merging: a running root a person set to todo is promoted by nothing", root, running.Phase)
	}
	if holders := slots(t, pool); len(holders) != 0 {
		t.Fatalf("slots = %#v, want none: the fixture seeds no row, and the pass promotes nothing that would take one for a running root", holders)
	}
	for _, started := range startsOf(t, pool, root) {
		if started.role != claim.RoleMerger {
			t.Fatalf("a %s of %s was started, want the merger alone: nothing of a running root is promoted again", started.role, root)
		}
	}
}
