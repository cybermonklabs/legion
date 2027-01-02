package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestAStopCannotSettleAnUnlocatedScopeOrCaptureItsReplacementOnReplay(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	seedTaskCustodyIssue(t, st)
	c := tmuxClaim("legion-LEGION-209-implementer")
	original := runtime.ExecutionScope{Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree}
	if err := st.OpenExecutionScope(ctx, original); err != nil {
		t.Fatal(err)
	}
	const event, seq = 16, 7
	bindings := []string{}
	capture := func() ([]runtime.ExecutionScope, bool, error) {
		t.Helper()
		var scopes []runtime.ExecutionScope
		var complete bool
		err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if err := CaptureTaskStopTargets(ctx, tx, c.Project, c.Issue, event, seq, &bindings); err != nil {
				return err
			}
			var err error
			scopes, err = TaskStopScopes(ctx, tx, c.Issue, event)
			if err != nil {
				return err
			}
			complete, err = CompleteTaskStopCut(ctx, tx, c.Issue, event)
			return err
		})
		return scopes, complete, err
	}
	if scopes, complete, err := capture(); err != nil || complete || len(scopes) != 1 ||
		scopes[0].Claim != original.Claim || scopes[0].Generation != original.Generation || scopes[0].Locator != nil {
		t.Fatalf("Stop with no locator = %+v, complete=%t, %v; want the original scope still held", scopes, complete, err)
	}
	original.Locator = c.Locator
	if err := st.RequestExecutionScopeStop(ctx, original); err != nil {
		t.Fatal(err)
	}
	if err := st.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
		Claim: original.Claim, Generation: original.Generation, Locator: original.Locator,
		Kind: runtime.ScopeLocalEnded, At: at(3),
	}); err != nil {
		t.Fatal(err)
	}
	if scopes, complete, err := capture(); err != nil || !complete || len(scopes) != 0 {
		t.Fatalf("Stop after exact proof = %+v, complete=%t, %v; want complete", scopes, complete, err)
	}
	replacement := original
	replacement.Generation++
	replacementLocator := *original.Locator
	replacementLocator.Incarnation = "24098:180000"
	replacement.Locator = &replacementLocator
	if err := st.OpenExecutionScope(ctx, replacement); err != nil {
		t.Fatal(err)
	}
	if scopes, complete, err := capture(); err != nil || !complete || len(scopes) != 0 {
		t.Fatalf("replayed Stop = %+v, complete=%t, %v; want no replacement affected", scopes, complete, err)
	}
	stored, found, err := st.ReadExecutionScope(ctx, replacement.Claim, replacement.Generation)
	if err != nil || !found || !stored.StopRequestedAt.IsZero() || !stored.EndedAt.IsZero() {
		t.Fatalf("the replay touched the replacement generation: %+v, found=%t, %v", stored, found, err)
	}
}

func TestHistoricalStopsWithoutBindingsDoNotBlockAnAlreadyReadmittedIssue(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	seedTaskCustodyIssue(t, st)
	const issue = "LEGION-209"
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `update issues set readmitted_seq = 8 where key = $1`, issue); err != nil {
			return err
		}
		for _, tc := range []struct {
			name string
			ids  []int64
			seq  int64
			hold bool
		}{
			{name: "old server omits bindings for a stop before readmission", seq: 7},
			{name: "old server omits bindings for a newer stop", seq: 9, hold: true},
			{name: "current server confirms an exact stop not yet settled", ids: []int64{12}, seq: 7, hold: true},
		} {
			hold, err := TaskStopBindingsWait(ctx, tx, issue, tc.ids, tc.seq)
			if err != nil || hold != tc.hold {
				t.Errorf("%s: start held = %t (%v), want %t", tc.name, hold, err, tc.hold)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
