package workflow

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func primaryApproval() intake.DispatchArtifact {
	return intake.DispatchArtifact{Key: "LEGION-208", ArtifactID: "artifact-208", Kind: intake.DispatchArtifactApproved,
		Version: 2, Mark: askSeq(9), Actor: askPerson}
}

// statusWrites decodes the queued dispatch_status rows of issue, oldest first.
func statusWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatal(err)
		}
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatal(err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return writes
}

func approvalRoot(status string) record.Issue {
	until := time.Date(2026, 9, 23, 1, 0, 0, 0, time.UTC)
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: status, Rank: "U", HandedOver: true, LingerUntil: &until}
}

func TestAPrimarySpecApprovalOnABacklogRootChangesNoStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		carry bool
	}{
		{name: "person approval"},
		{name: "Dispatch carry", carry: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedAt(t, pool, approvalRoot("backlog"), phase.Done)
			gate := record.DesignGate{Issue: key, ArtifactID: "artifact-208", LatestVersion: 2}
			fact := primaryApproval()
			if tc.carry {
				gate.ApprovedVersion, gate.ApprovedMark = new(1), askSeq(8)
				fact.ReviewKind, fact.CarriesVersion, fact.CarryKnown = new("person"), new(1), true
			}
			seedGate(t, pool, gate)
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyMirrored(t, pool, engine, "primary-approval", fact)
			applyMirrored(t, pool, engine, "primary-approval-replay", fact)
			assertApprovalDoesNotRestart(t, pool, "backlog")
			if got := gateState(t, pool, key); got.ApprovedVersion == nil || *got.ApprovedVersion != 2 || got.ApprovedMark.Seq != 9 {
				t.Fatalf("root gate after approval = %+v; want the approval of version 2 at sequence 9", got)
			}
		})
	}
}

func TestAStaleApprovalOpensNoAsk(t *testing.T) {
	t.Parallel()
	for _, superseded := range []bool{false, true} {
		name, want := "parked after approval", 2
		if superseded {
			name, want = "superseded approval", 3
		}
		t.Run(name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedAt(t, pool, approvalRoot("icebox"), phase.Done)
			gate := record.DesignGate{Issue: key, ArtifactID: "artifact-208", LatestVersion: 2}
			if superseded {
				gate.LatestVersion, gate.ApprovedVersion, gate.ApprovedMark = 3, new(3), askSeq(12)
			}
			seedGate(t, pool, gate)
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyMirrored(t, pool, engine, "park", intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: 10,
				Type: "issue.updated", Status: "icebox", Title: "root", Rank: "U", HandedOver: true})
			applyMirrored(t, pool, engine, "approval", primaryApproval())
			applyMirrored(t, pool, engine, "approval-replay", primaryApproval())
			assertApprovalDoesNotRestart(t, pool, "icebox")
			if got := gateState(t, pool, key); got.ApprovedVersion == nil || *got.ApprovedVersion != want {
				t.Fatalf("root gate after an earlier approval = %+v; want version %d", got, want)
			}
		})
	}
}

func TestAnApprovalOfALiveOrClosedRootsSpecIsAppliedToItsGateAsToday(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"in_progress", "done"} {
		t.Run(status, func(t *testing.T) {
			pool := migratedPool(t)
			root := approvalRoot(status)
			if status == "in_progress" {
				root.Phase, root.LingerUntil = phase.Admitted, nil
				seedIssue(t, pool, root)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0, AdmittedAt: time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)})
			} else {
				seedAt(t, pool, root, phase.Done)
			}
			seedGate(t, pool, record.DesignGate{Issue: root.Key, ArtifactID: "artifact-208", LatestVersion: 2})
			applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("approval", primaryApproval())
			if writes := statusWrites(t, pool, root.Key); len(writes) != 0 {
				t.Fatalf("approval queued status writes %+v; want none", writes)
			}
			if gate := gateState(t, pool, root.Key); gate.ApprovedVersion == nil || *gate.ApprovedVersion != 2 {
				t.Fatalf("root gate = %+v; want the approval of version 2", gate)
			}
			if kinds := noticeKinds(t, pool, root.Key); !containsNotice(kinds, "design-approved") {
				t.Fatalf("root notices = %v; want design-approved", kinds)
			}
		})
	}
}

func TestACarriedCopyOfABacklogRootsGateTakesTheApproval(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, approvalRoot("backlog"), phase.Done)
	parent := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: "LEGION-209", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-209", Project: "LEGION",
		Title: "carried child", Parent: &parent, Phase: phase.Merging, Generation: 2, Status: "retro", Rank: "V", HandedOver: true}, phase.Merging)
	for _, issue := range []string{parent, "LEGION-209"} {
		seedGate(t, pool, record.DesignGate{Issue: issue, ArtifactID: "artifact-208", LatestVersion: 2, ApprovedVersion: new(1)})
	}
	applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))("approval", primaryApproval())
	assertApprovalDoesNotRestart(t, pool, "backlog")
	for _, issue := range []string{parent, "LEGION-209"} {
		if got := gateState(t, pool, issue); got.ApprovedVersion == nil || *got.ApprovedVersion != 2 {
			t.Fatalf("%s gate = %+v; want the approval of version 2", issue, got)
		}
	}
	if kinds := noticeKinds(t, pool, "LEGION-209"); !slices.Equal(kinds, []record.NoticeKind{"carried-gate-opened"}) {
		t.Fatalf("the carried root's notices = %v, want carried-gate-opened once", kinds)
	}
}

func assertApprovalDoesNotRestart(t *testing.T, pool *pgxpool.Pool, status string) {
	t.Helper()
	const key = "LEGION-208"
	if got := statusWrites(t, pool, key); len(got) != 0 {
		t.Fatalf("primary approval queued status writes %+v; want none", got)
	}
	if root := recordedRoot(t, pool); root.Status != status || root.Phase != phase.Done {
		t.Fatalf("primary approval moved root to %s at %s; want %s at done", root.Status, root.Phase, status)
	}
	if asks := outboxStrings(t, pool, `select payload->>'question' from outbox where issue = $1 and kind = 'person_ask'`, key); len(asks) != 0 {
		t.Fatalf("primary approval opened person asks %q; want none", asks)
	}
}
