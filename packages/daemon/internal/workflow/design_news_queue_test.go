package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAGateWriteThatRaisesTheApprovedVersionQueuesOneReconcile(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: gatedRoot, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: gatedRoot, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing)
	seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: gateDoc, LatestVersion: 4, ApprovedVersion: new(4),
		ApprovedMark: record.EventMark{Seq: 9}, EverOpened: true})
	seedTold(t, pool, gatedRoot, record.AudienceHolder, map[record.DesignStep]int{record.DesignStepSpec: 4})
	seedTold(t, pool, gatedRoot, record.AudienceArchitect, map[record.DesignStep]int{record.DesignStepSpec: 4})
	engine := testEngine(config.DesignGateRootIssues, nil)

	applyMirrored(t, pool, engine, "version-5", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc,
		Kind: intake.DispatchArtifactVersion, Version: 5})
	assertOutboxCount(t, pool, "design_changes", 0)

	applyMirrored(t, pool, engine, "approved-5", stepApproval(gatedRoot, gateDoc, 5, record.EventMark{Seq: 11}))
	assertOutboxCount(t, pool, "design_changes", 1)

	applyMirrored(t, pool, engine, "version-6", intake.DispatchArtifact{Key: gatedRoot, ArtifactID: gateDoc,
		Kind: intake.DispatchArtifactVersion, Version: 6})
	applyMirrored(t, pool, engine, "approved-6", stepApproval(gatedRoot, gateDoc, 6, record.EventMark{Seq: 13}))
	if gate := gatesOf(t, pool, gatedRoot)[record.DesignStepSpec]; gate.ApprovedVersion == nil || *gate.ApprovedVersion != 6 {
		t.Fatalf("the spec gate = %+v, want it approved at 6: the second raise this case reads never happened", gate)
	}
	assertOutboxCount(t, pool, "design_changes", 1)
}
