package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAnUnresolvedExecutionScopeOutlastsItsClaimGeneration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dsn := migratedStoreTemplate.Clone(t, "legion_store_test")
	open := func() *Store {
		t.Helper()
		st, err := OpenGated(ctx, dsn, pg.Gate{Project: "LEGION"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		st.Pool().UseProject(testProject)
		t.Cleanup(st.Close)
		if _, err := st.PG().TakeEpoch(ctx); err != nil {
			t.Fatal(err)
		}
		return st
	}
	st := open()
	c := tmuxClaim("legion-LEGION-209-implementer")
	scope := runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
		Locator: c.Locator, StartBinding: "exact-permit",
	}
	if err := st.OpenExecutionScope(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		t.Fatal(err)
	}
	c.Generation++
	c.State, c.Locator = supervise.StateQueued, nil
	c.LastStartRow = 19
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}

	previous := st
	st = open()
	if err := previous.RequestExecutionScopeStop(ctx, scope); !errors.Is(err, pg.ErrDeposed) {
		t.Fatalf("the old project owner can update an execution scope: %v", err)
	}
	stored, found, err := st.ReadExecutionScope(ctx, c.Token, scope.Generation)
	if err != nil || !found || stored.StopRequestedAt.IsZero() || !sameScopeLocator(stored.Locator, scope.Locator) {
		t.Fatalf("read the stopped generation on the gated pool: %+v, found=%t, %v", stored, found, err)
	}
	scopes, err := st.UnresolvedIssueScopes(ctx, c.Project, c.Issue)
	if err != nil || len(scopes) != 1 || scopes[0].StopRequestedAt.IsZero() ||
		scopes[0].Generation != scope.Generation || scopes[0].Locator == nil ||
		scopes[0].Locator.Incarnation != scope.Locator.Incarnation {
		t.Fatalf("the older execution scope still holds the exact locator: %+v, %v", scopes, err)
	}
	proof := runtime.ExecutionScopeEnd{
		Claim: c.Token, Generation: scope.Generation, Locator: scope.Locator, Kind: runtime.ScopeLocalEnded,
		StartBinding: "another-permit", At: at(1),
	}
	if err := st.ResolveExecutionScope(ctx, proof); !errors.Is(err, ErrExecutionScopeChanged) {
		t.Fatalf("settlement with a different permit got %v, want identity refusal", err)
	}
	proof.StartBinding = scope.StartBinding
	wrong := *proof.Locator
	wrong.Incarnation = "31009:900123"
	proof.Locator = &wrong
	if err := st.ResolveExecutionScope(ctx, proof); !errors.Is(err, ErrExecutionScopeChanged) {
		t.Fatalf("settlement with a different incarnation got %v, want identity refusal", err)
	}
	proof.Locator = scope.Locator
	if err := st.ResolveExecutionScope(ctx, proof); err != nil {
		t.Fatalf("settle the recorded generation: %v", err)
	}
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		t.Fatalf("replay the stop: %v", err)
	}
	if scopes, err := st.UnresolvedClaimScopes(ctx, c.Token); err != nil || len(scopes) != 0 {
		t.Fatalf("replay cannot reopen the settled scope: %+v, %v", scopes, err)
	}
}

func TestOnlyARecordedUnissuedPermitCanBeSealed(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	legacy := runtime.ExecutionScope{
		Claim: c.Token, Generation: 4, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
	}
	issued, unissued := legacy, legacy
	issued.Generation, issued.StartBinding = 5, "issued-permit"
	unissued.Generation, unissued.StartBinding = 6, "unissued-permit"
	for _, scope := range []runtime.ExecutionScope{legacy, issued, unissued} {
		if err := st.OpenExecutionScope(ctx, scope); err != nil {
			t.Fatal(err)
		}
	}
	retrofitted := legacy
	retrofitted.StartBinding = "never-minted"
	if err := st.RequestExecutionScopeStop(ctx, retrofitted); !errors.Is(err, ErrExecutionScopeChanged) {
		t.Fatalf("the legacy scope cannot gain an unissued permit after capture: got %v", err)
	}
	issue := func(scope runtime.ExecutionScope) bool {
		t.Helper()
		var permitted bool
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			permitted, err = MarkExecutionScopeIssued(ctx, tx, scope.Claim, scope.Generation, scope.StartBinding)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return permitted
	}
	if !issue(issued) || issue(issued) {
		t.Fatal("the issued permit must be consumed exactly once")
	}
	for _, scope := range []runtime.ExecutionScope{legacy, issued, unissued} {
		if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
			t.Fatal(err)
		}
	}
	if issue(unissued) {
		t.Fatal("an outstanding stop must bar issuance")
	}
	seal := func(scope runtime.ExecutionScope) error {
		return st.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
			Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
			Kind: runtime.ScopeSealedNoStart, At: at(2),
		})
	}
	for _, scope := range []runtime.ExecutionScope{legacy, issued} {
		if err := seal(scope); !errors.Is(err, ErrExecutionScopeChanged) {
			t.Fatalf("sealing generation %d got %v, want refusal", scope.Generation, err)
		}
	}
	if err := seal(unissued); err != nil {
		t.Fatalf("seal the exact unissued permit: %v", err)
	}
	if err := st.OpenExecutionScope(ctx, unissued); err != nil {
		t.Fatalf("replay scope reservation: %v", err)
	}
	scopes, err := st.UnresolvedProjectScopes(ctx, c.Project)
	if err != nil || len(scopes) != 2 || scopes[0].Generation != legacy.Generation || scopes[1].Generation != issued.Generation {
		t.Fatalf("expected only the legacy and issued scopes to remain open: %+v, %v", scopes, err)
	}
}

func TestAnExecutionScopeStopIsVisibleInsideItsTransaction(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	scope := runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
	}
	rollback := errors.New("simulate the stop transaction rolling back")
	err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := RequestExecutionScopeStop(ctx, tx, scope); err != nil {
			return err
		}
		scopes, err := UnresolvedIssueScopes(ctx, tx, c.Project, c.Issue)
		if err != nil || len(scopes) != 1 || scopes[0].StopRequestedAt.IsZero() || scopes[0].Claim != c.Token {
			t.Fatalf("the transaction must see its own stop obligation: %+v, %v", scopes, err)
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatalf("stop transaction ended with %v, want rollback", err)
	}
	if scopes, err := st.UnresolvedIssueScopes(ctx, c.Project, c.Issue); err != nil || len(scopes) != 0 {
		t.Fatalf("a rolled-back obligation must not be visible: %+v, %v", scopes, err)
	}
}

func TestSixDistinctRetiredStopFailuresNotifyTheProjectControllerOnce(t *testing.T) {
	t.Parallel()
	ctx, base := t.Context(), migratedStore(t)
	st, err := OpenGated(ctx, base.Pool().Config().ConnString(), pg.Gate{Project: "LEGION"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	c := tmuxClaim("legion-LEGION-209-implementer")
	seedTaskCustodyIssue(t, base)
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	scope := runtime.ExecutionScope{
		Claim: c.Token, Generation: c.Generation, Project: c.Project, Issue: c.Issue, Tree: c.Tree, Locator: c.Locator,
	}
	if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Pool().Exec(ctx, `update issues set status = 'done', phase = 'done' where key = $1`, c.Issue); err != nil {
		t.Fatal(err)
	}
	if _, err := base.Pool().Exec(ctx, `update claims set state = 'queued', locator = null where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	retired, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || !retired.Over {
		t.Fatalf("retired claim not found: %+v, %t, %v", retired, found, err)
	}
	metadata, err := json.Marshal(map[string]any{
		"stage": "stop", "boundary": "runtime", "class": "transient",
		"code": "ServiceUnavailable", "cause": "stop_refused",
		"pendingStop": map[string]any{"locator": c.Locator, "generation": c.Generation},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(metadata, &retired.InfrastructureFailure); err != nil {
		t.Fatal(err)
	}
	retired.InfrastructureChanged = true
	for i := 1; i <= 7; i++ {
		f := retired.InfrastructureFailure
		f.ID, f.At = fmt.Sprintf("stop-%d", i), at(i)
		f.Detail = fmt.Sprintf("refusal %d", i)
		for range 2 {
			if over, err := st.PutClaim(ctx, retired); err != nil || !over {
				t.Fatalf("record %s of retired claim: retired %t, %v", f.ID, over, err)
			}
		}
		notices := controllerNotices(t, base)
		if i < 6 {
			if len(notices) != 0 {
				t.Fatalf("after %d distinct retired Stop failures got %d controller notices, want none", i, len(notices))
			}
			continue
		}
		if len(notices) != 1 {
			t.Fatalf("after %d distinct retired Stop failures got %d controller notices, want one", i, len(notices))
		}
		payload, err := record.DecodeOutboxPayload(notices[0])
		notice, ok := payload.(record.ControllerNotice)
		if err != nil || !ok || notices[0].Issue != c.Issue || notice.Kind != record.InfrastructureFailuresNotice ||
			!strings.Contains(notice.Reason, string(c.Token)) ||
			!strings.Contains(notice.Reason, "stop (runtime, transient, ServiceUnavailable, stop_refused): refusal 6") {
			t.Fatalf("want the sixth Stop failure on %s, got %s: %+v, %v", c.Issue, notices[0].Issue, payload, err)
		}
	}
	retired, found, err = st.ReadClaim(ctx, c.Token)
	if err != nil || !found || !retired.Over || retired.Generation != c.Generation || retired.Budgets != c.Budgets ||
		retired.InfrastructureFailure == nil || retired.InfrastructureFailure.ID != "stop-7" || retired.InfrastructureFailure.PendingStop == nil {
		t.Fatalf("the failed Stop must stay on the retired generation without a retry charge: %+v, %t, %v", retired, found, err)
	}
	if err := st.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
		Claim: scope.Claim, Generation: scope.Generation, Locator: scope.Locator, Kind: runtime.ScopeLocalEnded, At: at(8),
	}); err != nil {
		t.Fatal(err)
	}
	retired.InfrastructureFailure.PendingStop = nil
	retired.InfrastructureChanged = true
	if over, err := st.PutClaim(ctx, retired); err != nil || !over {
		t.Fatalf("record confirmed Stop of retired claim: retired %t, %v", over, err)
	}
	closed, found, err := st.ReadClaim(ctx, c.Token)
	if err != nil || !found || !closed.Over || closed.InfrastructureFailure == nil || closed.InfrastructureFailure.PendingStop != nil {
		t.Fatalf("the retired claim kept an already proven Stop: %+v, %t, %v", closed.InfrastructureFailure, found, err)
	}
	if notices := controllerNotices(t, base); len(notices) != 1 {
		t.Fatalf("after confirming the Stop got %d controller notices, want one", len(notices))
	}
}
