package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	basisAncestor = "LEGION-100"
	basisDoc      = "artifact-100"
)

var basisApprovedAt = time.Date(2026, 9, 22, 10, 0, 0, 0, time.UTC)
var basisEngineNow = time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)

func approvedBasis() *record.GateBasis {
	return &record.GateBasis{Issue: basisAncestor, ArtifactID: basisDoc, Version: 3, Approval: record.EventMark{Seq: 40, At: basisApprovedAt},
		Approver: "user:alice", Serves: []string{"dispatch://LEGION-100/spec#b-r1@v3", "dispatch://LEGION-100/spec#b-r2@v3"},
		Reason: "LEGION-208 delivers r1 and part of r2 of LEGION-100.", Session: "session-architect", RegisteredAt: basisEngineNow}
}

func pendingBasis() *record.GateBasis {
	basis := approvedBasis()
	basis.Version, basis.Approval, basis.Approver = 4, record.EventMark{}, ""
	basis.Serves = []string{"dispatch://LEGION-100/spec#b-r1@v4"}
	basis.Pending = &record.PendingBasis{Ask: "ask-100"}
	return basis
}

func seedLiveAncestor(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: basisAncestor, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: basisAncestor, Project: "LEGION", Title: "ancestor", Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "T",
		HandedOver: true, LastDispatchSeq: 1}, phase.Planning)
	seedTreeLifecycle(t, pool, basisAncestor)
}

func TestACatchUpNamesOnlyTheRecordedApprovalOfAnAncestor(t *testing.T) {
	t.Parallel()
	personal := 2
	own := record.DesignGate{Issue: gatedRoot, Step: record.DesignStepSpec, ArtifactID: gateDoc, LatestVersion: 4,
		ApprovedVersion: &personal, ApprovedMark: record.EventMark{Seq: 3, At: basisApprovedAt.Add(-time.Hour)}}
	pending := record.PendOnBasis(own, *pendingBasis(), "ask-100")
	for _, tc := range []struct {
		name  string
		gate  record.DesignGate
		basis bool
	}{
		{"an approved ancestor", record.OpenOnBasis(own, *approvedBasis()), true},
		{"a pending ancestor request", pending, false},
		{"an ended ancestor request", record.EndPendingBasis(pending), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedGatedTree(t, pool)
			seedGate(t, pool, tc.gate)
			claimReady(t, pool, testEngine(config.DesignGateRootIssues, nil), gatedRoot, claim.RoleArchitect, 1)
			if got := lastCatchUp(t, pool); len(got.Gates) != 0 || got.Carried {
				t.Fatalf("the catch-up reports legacy gate status: %+v", got)
			}
			text := strings.Join(catchUps(t, pool), "\n")
			if !strings.Contains(text, `Previously approved primary document "artifact-208", version 2.`) {
				t.Fatalf("the catch-up lost the previous approval of the root's own document: %s", text)
			}
			for _, want := range []string{`Previously approved primary document "artifact-100" of LEGION-100, version 3.`,
				"dispatch://LEGION-100/spec#b-r1@v3", "dispatch://LEGION-100/spec#b-r2@v3"} {
				if strings.Contains(text, want) != tc.basis {
					t.Errorf("the catch-up names %q = %t, want %t: %s", want, !tc.basis, tc.basis, text)
				}
			}
			if strings.Contains(text, "version 4") || strings.Contains(text, "ask-100") {
				t.Errorf("the catch-up reports a pending request or unapproved version: %s", text)
			}
		})
	}
}
