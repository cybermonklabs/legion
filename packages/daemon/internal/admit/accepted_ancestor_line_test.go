package admit

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// Starting a grandchild during an ancestor's retro or merge could let the ancestor merge
// a head that does not carry the new work. The admission hold must survive a gap in the
// recorded chain: the live-issue read omits a done parent that holds no slot.
func TestAnIssueBeneathAnAcceptedAncestorIsHeldThoughTheParentBetweenThemIsDone(t *testing.T) {
	t.Parallel()
	root, between, grandchild := "LEGION-10", "LEGION-11", "LEGION-12"
	parentOfChild, parentOfGrandchild := root, between
	// The root's own reviewed head is accepted and its merge awaited; the grandchild is the
	// issue a person moved to todo, recorded at admitted beneath the done child.
	issues := []record.Issue{
		{Key: root, Tree: root, Project: testProject, Title: root, Phase: phase.Merging, Generation: 1,
			Status: "retro", DispatchStatus: "retro", Rank: "A", HandedOver: true,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
		{Key: grandchild, Tree: root, Parent: &parentOfGrandchild, Project: testProject, Title: grandchild,
			Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "C", HandedOver: true,
			Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"},
	}
	// The child between them is done and holds no slot, so LiveIssues leaves it out; it is named
	// here only to say what the chain holds.
	_ = record.Issue{Key: between, Tree: root, Parent: &parentOfChild, Phase: phase.Done}

	approved := 1
	facts := record.LineFacts{
		Lifecycles: map[string]treelifecycle.Lifecycle{root: {Tree: root, Authority: treelifecycle.AuthorityWorkflow}},
		Gates: map[string]record.TreeGate{
			root: {Rows: map[record.DesignStep]record.DesignGate{record.DesignStepSpec: {Issue: root, Step: record.DesignStepSpec,
				LatestVersion: 1, ApprovedVersion: &approved, EverOpened: true,
				ApprovedMark: record.EventMark{Seq: 3, At: fixedNow.Add(-time.Hour)}}}},
		},
	}

	line, _ := record.Waiting(issues, nil, facts)
	for _, entry := range line {
		if entry.Issue.Key == grandchild {
			t.Fatalf("%s stands in the waiting line beneath %s, which awaits its merge: a done issue between them is a gap in the chain, not the end of it", grandchild, root)
		}
	}
}
