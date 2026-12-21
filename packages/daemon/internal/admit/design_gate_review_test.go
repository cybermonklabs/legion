package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var reviewedAt = fixedNow.Add(-time.Hour)

func seedGate(t *testing.T, pool *pgxpool.Pool, gate record.DesignGate) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutGate(t.Context(), tx, gate); err != nil {
			t.Fatalf("seed gate: %v", err)
		}
	})
}

func storedGate(t *testing.T, pool *pgxpool.Pool, key string) *record.DesignGate {
	t.Helper()
	var gate *record.DesignGate
	inTx(t, pool, func(tx pgx.Tx) {
		gates, err := record.NewStore().GatesOf(t.Context(), tx, key)
		if err != nil {
			t.Fatalf("read gate: %v", err)
		}
		gate = record.SpecGate(gates)
	})
	if gate == nil {
		t.Fatalf("issue %s has no design gate", key)
	}
	return gate
}

func applyFact(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string, fact intake.Fact) {
	t.Helper()
	if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", id, fact, admission.engine, admission); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

func gateNotices(t *testing.T, pool *pgxpool.Pool, key string, kind record.NoticeKind) []record.Notice {
	t.Helper()
	var got []record.Notice
	for _, effect := range effects(t, pool) {
		if notice, ok := effect.payload.(record.Notice); ok && effect.issue == key && notice.Kind == kind {
			got = append(got, notice)
		}
	}
	return got
}

func TestApprovedVersionsDoNotRequireGateRegistrationOrStartTheFirstPhase(t *testing.T) {
	t.Parallel()
	const key, spec, criteria = "LEGION-100", "artifact-root", "artifact-criteria"
	pool := migratedPool(t)
	admission := newAdmissionWithGate(t, 1, config.DesignGateRootIssues, nil)
	seedSlotted(t, pool, key, "A")
	issueView := &dispatch.Issue{Key: key, Project: testProject, PrimaryArtifactID: spec, VerificationArtifactID: criteria}

	for _, event := range []struct {
		id, artifact string
		version      int
		seq          int64
		kind         intake.DispatchArtifactKind
	}{
		{"approved-spec", spec, 4, 10, intake.DispatchArtifactApproved},
		{"approved-verification", criteria, 2, 11, intake.DispatchArtifactApproved},
		{"draft-spec", spec, 5, 12, intake.DispatchArtifactVersion},
		{"delayed-earlier-approval", spec, 3, 9, intake.DispatchArtifactApproved},
		{"replayed-approval", spec, 4, 10, intake.DispatchArtifactApproved},
		{"unrelated-approval", "artifact-other", 5, 13, intake.DispatchArtifactApproved},
	} {
		applyFact(t, pool, admission, event.id, intake.DispatchArtifact{
			Key: key, Issue: issueView, ArtifactID: event.artifact, Version: event.version,
			Kind: event.kind, Actor: alice, Mark: record.EventMark{Seq: event.seq, At: reviewedAt},
		})
	}

	if root := issue(t, pool, key); root.Phase != phase.Admitted || root.WorkStart != nil {
		t.Fatalf("the root after the reviews = %+v; want it admitted without work start", root)
	}
	assertSlots(t, pool, []record.Slot{{Issue: key, Index: 0, AdmittedAt: fixedNow}})
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		facts, err := record.TreeNewsFacts(t.Context(), records, tx, nil, key)
		if err != nil {
			t.Fatalf("read approved versions: %v", err)
		}
		if got := facts.Approvals[record.DesignStep("spec:"+spec)]; got.Artifact != spec || got.Version != 4 {
			t.Fatalf("the approved spec = %+v; want version 4, despite a draft and a delayed version 3 approval", got)
		}
		if got := facts.Approvals[record.DesignStep("criteria:"+criteria)]; got.Artifact != criteria || got.Version != 2 || len(facts.Approvals) != 2 {
			t.Fatalf("approved documents = %+v; want only the spec and version 2 of verification", facts.Approvals)
		}
		if opened, err := records.DesignOpenings(t.Context(), tx, []string{key}); err != nil || opened[key] {
			t.Fatalf("published opening before work start = %t, %v; want closed", opened[key], err)
		}
	})
}
