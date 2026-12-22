package record

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/jackc/pgx/v5"
)

// A staged candidate must survive a replay without becoming the plan in
// force. The active-plan read controls that the test sees only actual selection.
func TestStagingAPlanKeepsTheSelectedVersion(t *testing.T) {
	t.Parallel()
	ctx, records, st := context.Background(), NewStore(), migratedStore(t)
	const issue = "LEGION-515"
	const operation = "6f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f"
	competing := StagedPlanVersion{Issue: issue, Generation: 2, ArtifactID: planAuthor, Version: 3, ExpectedVersion: 1,
		Fact: json.RawMessage(`{"candidate":"other"}`), Operation: "8f1c2d3e-4b5a-4c6d-8e7f-0a1b2c3d4e5f", CreatedAt: planGivenAt}
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: issue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		putPlan(t, tx, v, nil, nil)
		staged := StagedPlanVersion{Issue: issue, Generation: 1, ArtifactID: planAuthor, Version: 2, ExpectedVersion: 1,
			Fact: json.RawMessage(`{"candidate":"first"}`), Operation: operation, CreatedAt: planGivenAt}
		for _, want := range []bool{true, false} {
			inserted, err := records.PutStagedPlanVersion(ctx, tx, staged)
			must(t, err)
			if inserted != want {
				t.Errorf("stage version 2: inserted %t, want %t", inserted, want)
			}
			staged.Fact = json.RawMessage(`{"candidate":"replay"}`)
		}
		pending, err := records.PendingStagedPlanVersion(ctx, tx, issue)
		must(t, err)
		if pending == nil || pending.Operation != operation {
			t.Fatalf("the pending candidate of %s = %+v; want %s", issue, pending, operation)
		}
		savepoint, err := tx.Begin(ctx)
		must(t, err)
		inserted, insertErr := records.PutStagedPlanVersion(ctx, savepoint, competing)
		must(t, savepoint.Rollback(ctx))
		if insertErr == nil || inserted {
			t.Fatalf("recorded two pending candidates for the same parent: %t, %v", inserted, insertErr)
		}
		got, err := records.StagedPlanVersion(ctx, tx, staged.Operation)
		must(t, err)
		var fact struct{ Candidate string }
		if got == nil || got.Issue != issue || got.ArtifactID != planAuthor || got.Version != 2 || got.Generation != 1 ||
			got.ExpectedVersion != 1 || got.State != "pending" || got.SettledAt != nil || !got.CreatedAt.Equal(planGivenAt) {
			t.Fatalf("staged version = %+v, want original candidate", got)
		}
		must(t, json.Unmarshal(got.Fact, &fact))
		if fact.Candidate != "first" {
			t.Errorf("the replay replaced the staged fact: %s", got.Fact)
		}
		active, err := records.Plan(ctx, tx, issue, 1)
		must(t, err)
		if active == nil || active.Version.Version != 1 {
			t.Errorf("staging activated a candidate: %+v", active)
		}
		must(t, records.CarryPlan(ctx, tx, issue, 1, 2, false))
		got, err = records.StagedPlanVersion(ctx, tx, operation)
		must(t, err)
		if got == nil || got.State != "pending" || got.Generation != 2 || got.ExpectedVersion != 1 {
			t.Fatalf("carry did not move the pending reservation: %+v", got)
		}
		must(t, records.SettleStagedPlanVersion(ctx, tx, operation, "refused", "BINDING_REFUSED", "The child already has a manager."))
		must(t, records.SettleStagedPlanVersion(ctx, tx, operation, "taken", "", ""))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got, err := NewStore().StagedPlanVersion(ctx, tx, operation)
		must(t, err)
		if got == nil || got.State != "refused" || got.Generation != 2 || got.Code != "BINDING_REFUSED" ||
			got.Message != "The child already has a manager." || got.SettledAt == nil || len(got.Fact) != 0 {
			t.Errorf("replay did not read the stored result without the candidate: %+v", got)
		}
		pending, err := NewStore().PendingStagedPlanVersion(ctx, tx, issue)
		must(t, err)
		if pending != nil {
			t.Errorf("a terminal receipt still reserves its parent: %+v", pending)
		}
		inserted, err := NewStore().PutStagedPlanVersion(ctx, tx, competing)
		must(t, err)
		if !inserted {
			t.Error("terminal receipt prevented a new valid candidate")
		}
	})
}
