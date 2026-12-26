package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func denyGoingReviewCredentials(t *testing.T, w commandWitness) {
	t.Helper()
	ctx := store.WithViewer(t.Context(), store.Viewer{Person: commandWitnessAlice, Sees: []string{commandWitnessProject}, Open: true})
	for _, table := range []string{"going_run_grants", "agent_tokens"} {
		name := pgx.Identifier{"public", table}.Sanitize()
		seedExec(t, w.db, "enable credential row security", `alter table `+name+` enable row level security`)
		seedExec(t, w.db, "withhold credential backing rows", `create policy going_review_credentials_denied on `+name+
			` as restrictive to dispatch_app using (false) with check (false)`)
		var count int
		if err := w.server.deps.Store.Pool.QueryRow(ctx, `select count(*) from `+name).Scan(&count); err != nil || count != 0 {
			t.Fatalf("ordinary request read of %s = %d (%v), want no credential rows", table, count, err)
		}
	}
}

func proposeTokenGoingReview(t *testing.T, w commandWitness, issue string) (string, agentwire.Client, goingplan.Plan, agentTokenResponse) {
	t.Helper()
	minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "review origin", "scopes": []string{model.ScopePerson}, "projects": []string{commandWitnessProject},
	}, "")
	requireCommandStatus(t, "mint the original run credential", minted, http.StatusCreated)
	token := decodeBody[agentTokenResponse](t, minted)
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Publish the chart title"}, token.Token)
	requireCommandStatus(t, "start the token-origin run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, request := e4Lease(t, w.server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: "Publish the chart title", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Published chart")}}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the token-origin plan: HTTP %d %s (%v)", answer.Status, answer.Body, err)
	}
	path := commandBarRuns + "/" + id
	return path, client, w.readPlan(t, path), token
}

func TestGoingReviewGrantRestoresItsRequestTransactionAndLocks(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	hidden := createTestIssue(t, w.bob, "HIDDEN", "A private chart")
	seedExec(t, w.db, "hide the unrelated chart", `update projects set visibility='private', owner=$1 where key='HIDDEN'`, commandWitnessBob)
	_, _, plan, token := proposeTokenGoingReview(t, w, issue)
	denyGoingReviewCredentials(t, w)
	ctx := store.WithViewer(t.Context(), store.Viewer{
		Person: commandWitnessAlice, Sees: []string{commandWitnessProject}, Session: "review-boundary", Open: true,
	})
	ctx = store.WithOwnerRules(ctx, "PUT /api/v2/going-runs/{id}/plan-review", []store.OwnerRule{store.OwnerReadsAccess, store.OwnerRevalidatesGoingRunGrant})
	tx, err := w.server.deps.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	state, until, err := goingrun.LockOwned(ctx, tx, plan.Run, commandWitnessAlice)
	if err != nil || state != "waiting" && state != "working" {
		t.Fatalf("lock the admitted owned run: %q (%v)", state, err)
	}
	stored, err := goingplan.PlanOf(ctx, tx, plan.Run, commandWitnessAlice)
	if err != nil || stored == nil || stored.Number != plan.Number || stored.Version != plan.Version || stored.State != "waiting" {
		t.Fatalf("read the admitted plan: %+v (%v)", stored, err)
	}
	var beforePID int
	var beforeSnapshot string
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), pg_current_snapshot()::text`).Scan(&beforePID, &beforeSnapshot); err != nil {
		t.Fatal(err)
	}
	for _, rules := range [][]store.OwnerRule{nil, {store.OwnerRecordsGoingRunGrant}} {
		undeclared := store.WithOwnerRules(ctx, "review without its revalidation rule", rules)
		if _, err := w.server.goingGrantCallerAsOwnerOn(undeclared, tx, plan.Run, until, true); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Fatalf("missing exact revalidation permission: %v", err)
		}
	}
	if _, err := w.server.goingGrantCallerOn(ctx, tx, plan.Run, until, true); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("without the review owner boundary: %v, want the withheld grant", err)
	}
	caller, err := w.server.goingGrantCallerAsOwnerOn(ctx, tx, plan.Run, until, true)
	if err != nil {
		t.Fatal(err)
	}
	credential := caller.actor.Credential
	if !caller.actor.SameAs(model.BrowserActor(commandWitnessAlice)) || credential == nil || credential.TokenID != token.ID ||
		credential.TokenName != "review origin" || !slices.Equal(credential.Scopes, []string{model.ScopePerson}) ||
		!slices.Equal(credential.Projects, []string{commandWitnessProject}) || caller.actor.Act == nil || caller.actor.Act.Run != plan.Run {
		t.Fatalf("revalidation changed the original credential: %+v", caller.actor)
	}
	assertSnapshotSettings(t, ctx, tx, commandWitnessProject, commandWitnessAlice, "review-boundary", "", true)
	var afterPID, count int
	var afterSnapshot string
	if err := tx.QueryRow(ctx, `select pg_backend_pid(), pg_current_snapshot()::text,
		(select count(*) from issues where key=$1)`, hidden).Scan(&afterPID, &afterSnapshot, &count); err != nil ||
		afterPID != beforePID || afterSnapshot != beforeSnapshot || count != 0 {
		t.Fatalf("revalidation changed its connection, snapshot or hidden content boundary: pid=%d/%d snapshot=%q/%q hidden=%d (%v)",
			afterPID, beforePID, afterSnapshot, beforeSnapshot, count, err)
	}
	_, err = w.server.goingGrantCallerAsOwnerOn(ctx, tx, "00000000-0000-0000-0000-000000000000", until, true)
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("missing original credential: %v", err)
	}
	assertSnapshotSettings(t, ctx, tx, commandWitnessProject, commandWitnessAlice, "review-boundary", "", true)
	backend, err := w.server.goingPlanBackend(ctx, tx, caller.actor)
	if err != nil {
		t.Fatal(err)
	}
	var hiddenRefusal goingplan.Refusal
	if err := backend.Authorize(ctx, e4Rename(t, hidden, "Must stay hidden"), nil); !errors.As(err, &hiddenRefusal) {
		t.Fatalf("credential revalidation gave the content backend an unrelated private issue: %v", err)
	}
	for _, lock := range []struct {
		name, statement, id string
	}{
		{"grant", `select run_id::text from going_run_grants where run_id=$1::uuid for update nowait`, plan.Run},
		{"token", `select id::text from agent_tokens where id=$1::uuid for update nowait`, token.ID},
	} {
		t.Run(lock.name, func(t *testing.T) {
			writer, err := w.db.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer writer.Rollback(t.Context())
			var id string
			var blocked *pgconn.PgError
			if err := writer.QueryRow(t.Context(), lock.statement, lock.id).Scan(&id); !errors.As(err, &blocked) || blocked.Code != "55P03" {
				t.Fatalf("the request did not retain its %s share lock: %v", lock.name, err)
			}
		})
	}
}

func TestGoingReviewRevalidatesOriginalTokenUnderServerDenial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
		want         int
	}{
		{name: "live", want: http.StatusOK},
		{name: "revoked", change: `update agent_tokens set revoked_at=clock_timestamp() where id=$1::uuid`, want: http.StatusConflict},
		{name: "expired", change: `update agent_tokens set expires_at=clock_timestamp()-interval '1 second' where id=$1::uuid`, want: http.StatusConflict},
		{name: "other_owner", change: `update agent_tokens set owner='bob@d.example' where id=$1::uuid`, want: http.StatusConflict},
		{name: "grant_missing", change: `delete from going_run_grants where token_id=$1::uuid`, want: http.StatusConflict},
		{name: "grant_other_person", change: `update going_run_grants set login='bob@d.example' where token_id=$1::uuid`, want: http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
			path, _, plan, token := proposeTokenGoingReview(t, w, issue)
			denyGoingReviewCredentials(t, w)
			before := w.issues(t)
			if tc.change != "" {
				seedExec(t, w.db, "change the original run credential", tc.change, token.ID)
			}
			res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "review the token-origin plan", res, tc.want)
			w.unchanged(t, before)
			if tc.want != http.StatusOK {
				if code, _ := refusalOf(t, res); code != apicode.GoingPlanChanged.Name() {
					t.Fatalf("credential refusal = %s", res.Body)
				}
				if saved := w.readPlan(t, path); saved.State != "waiting" || saved.Version != plan.Version {
					t.Fatalf("refused review changed the plan: %+v", saved)
				}
				return
			}
			if saved := decodeBody[goingplan.Plan](t, res); saved.State != "approved" || len(saved.Rows) != 1 || saved.Rows[0].State != "approved" {
				t.Fatalf("the live original credential did not approve its row: %s", res.Body)
			}
		})
	}
}

func TestGoingReviewRechecksOriginalTokenExpiryAfterItsPlanFrame(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	path, _, plan, token := proposeTokenGoingReview(t, w, issue)
	denyGoingReviewCredentials(t, w)
	before := w.issues(t)
	ctx := t.Context()
	holder, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, `lock table going_run_events in share mode`); err != nil {
		t.Fatal(err)
	}
	seedExec(t, w.db, "expire the original credential during review", `update agent_tokens set expires_at=clock_timestamp()+interval '5 seconds' where id=$1::uuid`, token.ID)
	req := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
	}, "")
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		res := httptest.NewRecorder()
		w.alice.ServeHTTP(res, req)
		responses <- res
	}()
	testwait.Until(t, "the token-origin review to reach its plan frame", func() (int, bool) {
		select {
		case early := <-responses:
			t.Fatalf("review answered before its plan frame: HTTP %d %s", early.Code, early.Body)
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting == 1
	})
	testwait.Until(t, "the original token to expire while review waits", func() (bool, bool) {
		var expired bool
		if err := holder.QueryRow(ctx, `select expires_at <= clock_timestamp() from agent_tokens where id=$1::uuid`, token.ID).Scan(&expired); err != nil {
			t.Fatal(err)
		}
		return expired, expired
	})
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	res := awaitResponse(t, responses)
	requireCommandStatus(t, "the original token expired after the first revalidation", res, http.StatusConflict)
	if code, _ := refusalOf(t, res); code != apicode.GoingPlanChanged.Name() {
		t.Fatalf("late credential refusal = %s", res.Body)
	}
	if saved := w.readPlan(t, path); saved.State != "waiting" || saved.Version != plan.Version {
		t.Fatalf("late credential refusal changed the plan: %+v", saved)
	}
	w.unchanged(t, before)
}

func TestGoingReviewRejectsChangedOriginalSignInUnderServerDenial(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, change string
	}{
		{name: "generation_changed", change: `update going_run_grants set generation=generation+1 where run_id=$1::uuid`},
		{name: "expired", change: `update going_run_grants set expires_at=clock_timestamp()-interval '1 second' where run_id=$1::uuid`},
		{name: "other_person", change: `update going_run_grants set login='bob@d.example' where run_id=$1::uuid`},
		{name: "missing", change: `delete from going_run_grants where run_id=$1::uuid`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
			path, _ := w.propose(t, "Publish the chart title", e4Rename(t, issue, "Published chart"))
			plan := w.readPlan(t, path)
			denyGoingReviewCredentials(t, w)
			before := w.issues(t)
			seedExec(t, w.db, "change only the run's original sign-in", tc.change, plan.Run)
			res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "review with a changed original sign-in", res, http.StatusConflict)
			if code, _ := refusalOf(t, res); code != apicode.GoingPlanChanged.Name() {
				t.Fatalf("original sign-in refusal = %s", res.Body)
			}
			w.unchanged(t, before)
			if saved := w.readPlan(t, path); saved.State != "waiting" || saved.Version != plan.Version {
				t.Fatalf("refused review changed the plan: %+v", saved)
			}
		})
	}
}

func TestGoingWorkerGrantRevalidationKeepsTheContentRouteViewer(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Unpublished chart")
	hidden := createTestIssue(t, w.bob, "HIDDEN", "A private chart")
	seedExec(t, w.db, "hide the unrelated chart", `update projects set visibility='private', owner=$1 where key='HIDDEN'`, commandWitnessBob)
	path, client, plan, token := proposeTokenGoingReview(t, w, issue)
	denyGoingReviewCredentials(t, w)
	requireCommandStatus(t, "approve under credential denial", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	request := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{
		Person: commandWitnessAlice, Sees: []string{commandWitnessProject}, Session: "worker-boundary", Open: true,
	}), "worker content mutation", []store.OwnerRule{store.OwnerReadsAccess})
	tx, err := w.server.deps.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	listener := &AgentListener{s: w.server}
	caller, refused := listener.authorizeCallOn(ctx, tx, request, true)
	if refused != nil || !caller.actor.SameAs(model.BrowserActor(commandWitnessAlice)) ||
		caller.actor.Credential == nil || caller.actor.Credential.TokenID != token.ID {
		t.Fatalf("the leased worker lost its original token credential: %+v (%v)", caller.actor, refused)
	}
	assertSnapshotSettings(t, ctx, tx, commandWitnessProject, commandWitnessAlice, "worker-boundary", "", true)
	var hiddenCount, grants, tokens int
	if err := tx.QueryRow(ctx, `select (select count(*) from issues where key=$1),
		(select count(*) from going_run_grants where run_id=$2::uuid),
		(select count(*) from agent_tokens where id=$3::uuid)`, hidden, plan.Run, token.ID).
		Scan(&hiddenCount, &grants, &tokens); err != nil || hiddenCount != 0 || grants != 0 || tokens != 0 {
		t.Fatalf("worker backing reads escaped to content: hidden=%d grants=%d tokens=%d (%v)", hiddenCount, grants, tokens, err)
	}
	if err := store.RequireOwnerRule(ctx, store.OwnerRevalidatesGoingRunGrant); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("worker callback changed the content route's declared rules: %v", err)
	}
	stale := request
	stale.LeaseToken = "00000000-0000-0000-0000-000000000000"
	if _, refused := listener.authorizeCallOn(ctx, tx, stale, true); refused == nil || refused.Code != agentwire.CodeStaleLease {
		t.Fatalf("a stale lease reached the worker's credential boundary: %v", refused)
	}
	assertSnapshotSettings(t, ctx, tx, commandWitnessProject, commandWitnessAlice, "worker-boundary", "", true)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("execute through the canonical content route with hidden backing rows: HTTP %d %s (%v)", answer.Status, answer.Body, err)
	}
	e4IssueTitle(t, w.alice, issue, "", "Published chart")
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}
