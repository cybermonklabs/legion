package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestFirstAdmissionHonorsTheHoldProvedByDispatch(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, nil)
	stopped := intake.ListedIssue(dispatch.IssueSummary{Key: "LEGION-422", Title: "stopped root", Status: "todo", Rank: "A", HandedOver: true,
		LastSeq: 8, ResolvedRepo: "acme/widgets"})
	stopped.AdmissionStopSeq = 6
	control := intake.ListedIssue(dispatch.IssueSummary{Key: "LEGION-423", Title: "eligible root", Status: "todo", Rank: "B", HandedOver: true,
		LastSeq: 2, ResolvedRepo: "acme/widgets"})
	reconcileListed(t, pool, admission, []intake.DispatchIssue{stopped, control}, 1, 1, true)
	if got := maybeIssue(t, pool, stopped.Key); got != nil {
		t.Errorf("the first listing made a local admission for the root Dispatch still holds at 6: %+v", got)
	}
	if got := maybeIssue(t, pool, control.Key); got == nil {
		t.Fatal("the same listing did not admit the eligible root")
	}
}

func TestFirstAdmissionNamesTheStandingReviewAtItsOriginalMark(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	const key, ref, artifact = "LEGION-424", "dispatch://LEGION-424/spec", "primary-spec"
	first := intake.ListedIssue(dispatch.IssueSummary{Key: key, Title: "resumed root", Status: "todo", Rank: "A", HandedOver: true,
		LastSeq: 8, ResolvedRepo: "acme/widgets"})
	first.AdmissionReview = &record.ParkedDecision{Issue: key, Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:alice", At: fixedNow,
		Seq: 5, Artifact: artifact, Version: 2}
	reconcileListed(t, pool, admission, []intake.DispatchIssue{first}, 1, 1, true)
	starts := architectStartRows(t, pool)
	if len(starts) != 1 || starts[0].Kept == nil || len(starts[0].Kept.Decisions) != 1 {
		t.Fatalf("the first architect must receive one standing review with its source: %+v", starts)
	}
	got := starts[0].Kept.Decisions[0]
	if got.Issue != key || got.Ref != ref || got.Decision != record.DecisionDesignApproved || got.Actor != "user:alice" ||
		!got.At.Equal(fixedNow) || got.Seq != 5 || got.Artifact != artifact || got.Version != 2 {
		t.Fatalf("the first architect received a different review: %+v", got)
	}
}

func TestAWaitingRootsFirstArchitectReceivesTheLaterPrimaryReview(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		event      intake.DispatchArtifactKind
		decision   record.DecisionKind
		version    int
		readmitted bool
	}{
		{name: "a newer approval", event: intake.DispatchArtifactApproved, decision: record.DecisionDesignApproved, version: 3},
		{name: "a changes request", event: intake.DispatchArtifactChangesRequested, decision: record.DecisionDesignChangesRequested, version: 2},
		{name: "a later approval after a retained readmission", event: intake.DispatchArtifactApproved, decision: record.DecisionDesignApproved, version: 3, readmitted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, nil)
			const busy, key, ref, artifact = "LEGION-425", "LEGION-426", "dispatch://LEGION-426/spec", "primary-spec"
			seedSlotted(t, pool, busy, "A")
			first := intake.ListedIssue(dispatch.IssueSummary{Key: key, Title: "resumed root", Status: "todo", Rank: "B", HandedOver: true,
				LastSeq: 8, ResolvedRepo: "acme/widgets"})
			first.AdmissionReview = &record.ParkedDecision{Issue: key, Ref: ref, Decision: record.DecisionDesignApproved, Actor: "user:alice", At: fixedNow,
				Seq: 5, Artifact: artifact, Version: 2}
			if tc.readmitted {
				parkRootIn(t, pool, key, "backlog")
				inTx(t, pool, func(tx pgx.Tx) {
					if err := admission.store.AddParkedDecision(t.Context(), tx, *first.AdmissionReview); err != nil {
						t.Fatal(err)
					}
				})
				readmit(t, pool, admission, key)
			} else {
				reconcileListed(t, pool, admission, []intake.DispatchIssue{first}, 1, 1, true)
			}
			if local := maybeIssue(t, pool, key); local == nil || local.Status != "todo" || len(architectStartRows(t, pool)) != 0 {
				t.Fatalf("premise: the resumed root must still wait for its first slot, got %+v", local)
			}
			mark := record.EventMark{Seq: 9, At: fixedNow.Add(time.Minute)}
			review := intake.DispatchArtifact{Key: key, ArtifactID: artifact, Kind: tc.event, Version: tc.version, Mark: mark,
				Actor: dispatch.Actor{Kind: "user", ID: "alice"}, Issue: &dispatch.Issue{Key: key, Project: testProject, Status: "todo",
					HandedOver: true, PrimaryArtifactID: artifact, LastSeq: mark.Seq}}
			if _, err := applyRankedFact(t, t.Context(), pool, "dispatch", "later-review", review, admission.engine, admission); err != nil {
				t.Fatalf("apply the later primary review: %v", err)
			}
			apply(t, pool, admission, "free-slot", intake.DispatchIssue{Key: busy, Title: busy, Rank: "A", Status: "backlog", HandedOver: true,
				ResolvedRepo: "acme/widgets", Seq: 10, Type: "issue.updated"}, admission.engine)
			starts := architectStartRows(t, pool)
			if len(starts) != 1 || starts[0].Kept == nil || len(starts[0].Kept.Decisions) != 1 {
				t.Fatalf("the first architect must receive exactly the later primary review: %+v", starts)
			}
			if tc.readmitted && starts[0].Generation != 2 {
				t.Fatalf("the first start was not for the readmitted generation: %+v", starts[0])
			}
			got := starts[0].Kept.Decisions[0]
			if got.Decision != tc.decision || got.Version != tc.version || got.Seq != mark.Seq || !got.At.Equal(mark.At) {
				t.Fatalf("the first architect received %+v, want %s version %d at revision %d", got, tc.decision, tc.version, mark.Seq)
			}
		})
	}
}
