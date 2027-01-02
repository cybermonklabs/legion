package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestLiveClaimsBetweenThePodRoomAndExecutionScopeMigrations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		version     int
		pendingStop bool
	}{
		{name: "before infrastructure failures", version: 20270102022006},
		{name: "before execution scopes", version: 20270102030706, pendingStop: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, st := t.Context(), emptyStore(t)
			migrateThrough(t, st, tc.version)
			seedTaskCustodyIssue(t, st)
			c := tmuxClaim("legion-legion-legion-209-implementer")
			if _, err := st.Pool().Exec(ctx, `insert into claims
				(token, project, tree, issue, role, generation, state, session, session_file, locator,
				launch_failures, prompt_failures, prompt_retires, uncertain_streak, update_round,
				update_opened_at, update_round_epoch_opened_at, update_round_withdrawals)
				values ($1, $2, $3, $4, $5, $6, 'idle', $7, $8, $9::jsonb, 0, 0, 0, 0, 'pod:old', now(), now(), 2)`,
				c.Token, c.Project, c.Tree, c.Issue, c.Role, c.Generation, c.Session, c.SessionFile, c.Locator); err != nil {
				t.Fatal(err)
			}
			if tc.pendingStop {
				if _, err := st.Pool().Exec(ctx, `update claims set state = 'queued',
					infrastructure_failure = jsonb_build_object('stage', 'stop', 'boundary', 'runtime',
						'class', 'transient', 'code', 'StopUnconfirmed', 'cause', 'stop_refused', 'pendingStop',
						jsonb_build_object('locator', locator, 'generation', generation)), locator = null
					where token = $1`, c.Token); err != nil {
					t.Fatal(err)
				}
			}
			live, err := st.LiveClaims(ctx, c.Project)
			if err != nil || len(live) != 1 {
				t.Fatalf("read live claims at migration %d: %d, %v", tc.version, len(live), err)
			}
			got := live[0]
			if got.Token != c.Token || got.Generation != c.Generation || got.Session != c.Session ||
				got.UpdateRoundWithdrawals != 2 || !got.UnresolvedExecutionScopes || got.ExecutionStopOwed {
				t.Fatalf("the intermediate claim reader lost data or inferred durable proof: %+v", got)
			}
			loc := got.Locator
			if tc.pendingStop {
				loc = got.UnconfirmedInfrastructureStop()
			}
			if !sameScopeLocator(loc, c.Locator) {
				t.Fatalf("the reader returned locator %+v, want the recorded %+v", loc, c.Locator)
			}

			requireScopeSchema := func(err error) {
				t.Helper()
				var missing *pgconn.PgError
				if !errors.As(err, &missing) || !(missing.Code == "42P01" && strings.Contains(missing.Message, "execution_scopes") ||
					!tc.pendingStop && missing.Code == "42703" && strings.Contains(missing.Message, "infrastructure_failure")) {
					t.Errorf("read that requires the missing migration returned %v", err)
				}
			}
			_, found, err := st.ReadExecutionScope(ctx, c.Token, c.Generation)
			if found {
				t.Fatal("the reader returned proof from a table that has not been migrated")
			}
			requireScopeSchema(err)
			_, err = st.UnresolvedClaimScopes(ctx, c.Token)
			requireScopeSchema(err)
			_, _, _, err = st.TmuxScopeByStopBootToken(ctx, c.Project, c.BootTokenHash)
			requireScopeSchema(err)
			_, err = st.StoredClaimMayRun(ctx, c.Token, c.LastStartRow)
			requireScopeSchema(err)
			_, _, err = st.ReadClaim(ctx, c.Token)
			requireScopeSchema(err)
		})
	}
}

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
		Locator: c.Locator, StartBinding: "exact-binding",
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
		StartBinding: "another-binding", At: at(1),
	}
	if err := st.ResolveExecutionScope(ctx, proof); !errors.Is(err, ErrExecutionScopeChanged) {
		t.Fatalf("settlement with a different binding got %v, want identity refusal", err)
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

func TestAnExecutionScopeRefusalRequiresItsRecordedStartIdentity(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	legacy := runtime.ExecutionScope{
		Claim: c.Token, Generation: 4, Project: c.Project, Issue: c.Issue, Tree: c.Tree,
	}
	located, refused := legacy, legacy
	located.Generation, located.StartBinding, located.Locator = 5, "located-start", c.Locator
	refused.Generation, refused.StartBinding = 6, "refused-start"
	for _, scope := range []runtime.ExecutionScope{legacy, located, refused} {
		if err := st.OpenExecutionScope(ctx, scope); err != nil {
			t.Fatal(err)
		}
	}
	retrofitted := legacy
	retrofitted.StartBinding = "different-start"
	if err := st.RequestExecutionScopeStop(ctx, retrofitted); !errors.Is(err, ErrExecutionScopeChanged) {
		t.Fatalf("a stop cannot attach a binding to a historical scope: %v", err)
	}
	for _, scope := range []runtime.ExecutionScope{legacy, located, refused} {
		if err := st.RequestExecutionScopeStop(ctx, scope); err != nil {
			t.Fatal(err)
		}
	}
	refuse := func(scope runtime.ExecutionScope) error {
		return st.ResolveExecutionScope(ctx, runtime.ExecutionScopeEnd{
			Claim: scope.Claim, Generation: scope.Generation, StartBinding: scope.StartBinding,
			Kind: runtime.ScopeStartRefused, At: at(2),
		})
	}
	wrong := refused
	wrong.StartBinding = "another-start"
	for _, scope := range []runtime.ExecutionScope{legacy, located, wrong} {
		if err := refuse(scope); !errors.Is(err, ErrExecutionScopeChanged) {
			t.Fatalf("refusal of generation %d with binding %q got %v, want identity refusal", scope.Generation, scope.StartBinding, err)
		}
	}
	if err := refuse(refused); err != nil {
		t.Fatalf("record the exact pre-start refusal: %v", err)
	}
	if err := st.OpenExecutionScope(ctx, refused); err != nil {
		t.Fatalf("replay scope reservation: %v", err)
	}
	scopes, err := st.UnresolvedProjectScopes(ctx, c.Project)
	if err != nil || len(scopes) != 2 || scopes[0].Generation != legacy.Generation || scopes[1].Generation != located.Generation {
		t.Fatalf("the historical and located scopes still require proof, got %+v, %v", scopes, err)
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
