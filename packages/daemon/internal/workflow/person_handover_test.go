package workflow

import (
	"encoding/json"
	"reflect"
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

func statusWrites(t *testing.T, pool *pgxpool.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read status writes: %v", err)
	}
	defer rows.Close()
	var writes []record.StatusWrite
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			t.Fatalf("scan status write: %v", err)
		}
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode status write %s: %v", payload, err)
		}
		writes = append(writes, write)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate status writes: %v", err)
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

func TestAnApprovalTheParkedRootsGateWouldNotTakeLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name   string
		policy config.DesignGate
		gate   record.DesignGate
	}{
		{name: "an approval of a version older than the gate's latest", policy: config.DesignGateRootIssues,
			gate: record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 3}},
		{name: "an approval a later changes request of its version superseded", policy: config.DesignGateRootIssues,
			gate: record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 2,
				ToldChangesVersion: new(2), ToldChangesReason: "split the migration", ToldChangesMark: askSeq(12)}},
		{name: "an approval under gates.design off", policy: config.DesignGateOff,
			gate: record.DesignGate{Issue: key, Step: record.DesignStepSpec, ArtifactID: "artifact-208", LatestVersion: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, approvalRoot("backlog"), phase.Done)
			seedGate(t, pool, tc.gate)

			applyFacts(t, pool, testEngine(tc.policy, nil))("approval", primaryApproval())

			assertApprovalDoesNotRestart(t, pool, "backlog")
			if got := gateState(t, pool, key); !reflect.DeepEqual(got, tc.gate) {
				t.Fatalf("the parked root's gate = %#v, want it left as %#v", got, tc.gate)
			}
		})
	}
}

func TestAStaleApprovalOpensNoAsk(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		parkSeq    int64
		superseded bool
	}{
		{name: "parked after approval", parkSeq: 10},
		{name: "superseded approval", parkSeq: 10, superseded: true},
		{name: "parked before approval", parkSeq: 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "LEGION-208"
			pool := migratedPool(t)
			seedAt(t, pool, approvalRoot("icebox"), phase.Done)
			gate := record.DesignGate{Issue: key, ArtifactID: "artifact-208", LatestVersion: 2}
			want := 2
			if tc.superseded {
				want = 3
				gate.LatestVersion, gate.ApprovedVersion, gate.ApprovedMark = 3, new(3), askSeq(12)
			}
			seedGate(t, pool, gate)
			engine := testEngine(config.DesignGateRootIssues, nil)
			applyMirrored(t, pool, engine, "park", intake.DispatchIssue{Key: key, ResolvedRepo: "sjawhar/legion", Seq: tc.parkSeq,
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
	if writes := statusWrites(t, pool, "LEGION-209"); len(writes) != 0 {
		t.Fatalf("the carried root's status writes = %#v; want none", writes)
	}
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
