package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
)

type planReviewGrant struct {
	kind, login string
	generation  *int64
	token       *string
}

func readPlanReviewGrant(t *testing.T, w commandWitness, run string) planReviewGrant {
	t.Helper()
	var grant planReviewGrant
	if err := w.db.Pool.QueryRow(t.Context(), `select kind, login, generation, token_id::text
		from going_run_grants where run_id = $1`, run).Scan(&grant.kind, &grant.login, &grant.generation, &grant.token); err != nil {
		t.Fatal(err)
	}
	return grant
}

func signInAgain(t *testing.T, w commandWitness, login string) (http.Handler, int64) {
	t.Helper()
	sessions := peoplestore.NewPgSessionStore(w.db.Pool)
	if err := sessions.RevokeSessions(t.Context(), login); err != nil {
		t.Fatal(err)
	}
	generation, err := sessions.EnsureSession(t.Context(), login)
	if err != nil {
		t.Fatal(err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
	if err != nil {
		t.Fatal(err)
	}
	return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		r.AddCookie(cookie)
		w.handler.ServeHTTP(rw, r.WithContext(t.Context()))
	}), generation
}

func TestAnApprovalFromAnotherSignInMovesTheRunToItAndWritesItsRowsOnceAsThePerson(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		start func(t *testing.T, w commandWitness, words string) string
		end   func(t *testing.T, w commandWitness) (http.Handler, int64)
	}{
		{
			name: "the agent token that started the run is revoked",
			start: func(t *testing.T, w commandWitness, words string) string {
				token := personalTokenOwnedBy(t, w.db, commandWitnessAlice, model.ScopePerson)
				started := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, token)
				requireCommandStatus(t, "start the run with alice's agent token", started, http.StatusCreated)
				return decodeBody[struct{ ID string }](t, started).ID
			},
			end: func(t *testing.T, w commandWitness) (http.Handler, int64) {
				seedExec(t, w.db, "revoke alice's agent token", `update agent_tokens set revoked_at = now() where owner = $1`, commandWitnessAlice)
				var generation int64
				if err := w.db.Pool.QueryRow(t.Context(), `select generation from user_sessions where login = $1`, commandWitnessAlice).Scan(&generation); err != nil {
					t.Fatal(err)
				}
				return w.alice, generation
			},
		},
		{
			name: "the sign-in that started the run signed out",
			start: func(t *testing.T, w commandWitness, words string) string {
				started := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, "")
				requireCommandStatus(t, "start the run with alice's sign-in", started, http.StatusCreated)
				return decodeBody[struct{ ID string }](t, started).ID
			},
			end: func(t *testing.T, w commandWitness) (http.Handler, int64) {
				return signInAgain(t, w, commandWitnessAlice)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			id := tc.start(t, w, "rename "+issue)
			path := commandBarRuns + "/" + id
			client, request := e4Lease(t, w.server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the issue", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, "Renamed ferry work"),
			}}
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("store the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			plan := w.readPlan(t, path)
			started := readPlanReviewGrant(t, w, id)
			alice, generation := tc.end(t, w)

			review := struct {
				Decision string        `json:"decision"`
				Plan     int           `json:"plan"`
				Version  string        `json:"version"`
				Rows     []commandTick `json:"rows"`
			}{"approve", plan.Number, plan.Version, []commandTick{{Row: 0, Tick: true}}}
			refused := dispatchRequest(t, w.bob, http.MethodPut, path+"/plan-review", review, "")
			requireCommandStatus(t, "bob approves alice's plan", refused, http.StatusNotFound)
			if after := readPlanReviewGrant(t, w, id); after.kind != started.kind || after.login != started.login {
				t.Fatalf("bob's refused approval moved the run's grant: %+v, want %+v", after, started)
			}

			approved := dispatchRequest(t, alice, http.MethodPut, path+"/plan-review", review, "")
			requireCommandStatus(t, "alice approves from another sign-in", approved, http.StatusOK)
			moved := readPlanReviewGrant(t, w, id)
			if moved.kind != goingGrantSignIn || moved.login != commandWitnessAlice || moved.generation == nil ||
				*moved.generation != generation || moved.token != nil {
				t.Fatalf("the run's grant after the approval = %+v; want alice's sign-in of generation %d", moved, generation)
			}

			applyCommandRows(t, client, id, []int{0})
			e4IssueTitle(t, alice, issue, "", "Renamed ferry work")
			var writes int
			var writer, token string
			if err := w.db.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(actor->>'id'), ''),
				coalesce(min(actor->'act'->>'token_id'), '') from events where issue_key = $1 and actor->'act'->>'run' = $2`,
				issue, id).Scan(&writes, &writer, &token); err != nil {
				t.Fatal(err)
			}
			if writes != 1 || writer != commandWitnessAlice || token != "" {
				t.Fatalf("the run wrote %d events as %q with token %q; want one, as alice, with her sign-in", writes, writer, token)
			}
			if again, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "second-claim"}); err != nil || again.Run != nil {
				t.Fatalf("a second claim found %+v, %v; want no run", again.Run, err)
			}
		})
	}
}

func TestAnApprovalFromAnEndedSignInARemovedMemberOrAnAgentTokenOfThePersonLeavesTheRunAsItWas(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		code   string
		send   func(t *testing.T, w commandWitness, path string, review any) *httptest.ResponseRecorder
	}{
		{
			name: "a sign-in of the person that ended", status: http.StatusUnauthorized,
			send: func(t *testing.T, w commandWitness, path string, review any) *httptest.ResponseRecorder {
				if err := peoplestore.NewPgSessionStore(w.db.Pool).RevokeSessions(t.Context(), commandWitnessAlice); err != nil {
					t.Fatal(err)
				}
				return dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", review, "")
			},
		},
		{
			name: "a sign-in of a person who is no longer a member", status: http.StatusUnauthorized, code: apicode.NoIdentity.Name(),
			send: func(t *testing.T, w commandWitness, path string, review any) *httptest.ResponseRecorder {
				seedExec(t, w.db, "end alice's membership", `update people set refresh_token = null, confirmed_at = null where email = $1`, commandWitnessAlice)
				return dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", review, "")
			},
		},
		{
			name: "an agent token of the person that holds every scope the route asks", status: http.StatusForbidden,
			code: apicode.OAuthScopeRequired.Name(),
			send: func(t *testing.T, w commandWitness, path string, review any) *httptest.ResponseRecorder {
				token := personalTokenOwnedBy(t, w.db, commandWitnessAlice, model.ScopePerson, model.ScopeApprove)
				return agentRequest(t, w.handler, http.MethodPut, path+"/plan-review", review, token)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			token := personalTokenOwnedBy(t, w.db, commandWitnessAlice, model.ScopePerson)
			started := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "rename " + issue}, token)
			requireCommandStatus(t, "start the run with alice's agent token", started, http.StatusCreated)
			id := decodeBody[struct{ ID string }](t, started).ID
			path := commandBarRuns + "/" + id
			client, request := e4Lease(t, w.server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename the issue", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, "Renamed ferry work"),
			}}
			if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("store the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			plan := w.readPlan(t, path)
			before := readPlanReviewGrant(t, w, id)

			refused := tc.send(t, w, path, struct {
				Decision string        `json:"decision"`
				Plan     int           `json:"plan"`
				Version  string        `json:"version"`
				Rows     []commandTick `json:"rows"`
			}{"approve", plan.Number, plan.Version, []commandTick{{Row: 0, Tick: true}}})
			if tc.code == "" {
				requireCommandStatus(t, "approve from "+tc.name, refused, tc.status)
			} else {
				requireRefused(t, refused, tc.status, tc.code)
			}
			after := readPlanReviewGrant(t, w, id)
			if after.kind != before.kind || after.login != before.login || after.token == nil || before.token == nil || *after.token != *before.token {
				t.Fatalf("the refused approval changed the run's grant: %+v, want %+v", after, before)
			}
			var planState string
			if err := w.db.Pool.QueryRow(t.Context(), `select state from going_plans where run_id = $1 and plan = $2`, id, plan.Number).Scan(&planState); err != nil || planState != "waiting" {
				t.Fatalf("the refused approval left the plan %q (%v); want waiting", planState, err)
			}
			e4IssueTitle(t, w.bob, issue, "", "Original ferry work")
		})
	}
}

func TestAPlanApprovedWhereNothingCarriesOutRunsKeepsWaitingAndCanStillBeRejected(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	started := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: "rename " + issue}, "")
	requireCommandStatus(t, "start the run", started, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, started).ID
	path := commandBarRuns + "/" + id
	worker, err := w.server.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	client := agentwire.Client{Path: worker.Path(), Secret: worker.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "the-only-worker"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
	}
	proposed, err := client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1,
		Kind: agentwire.KindPlan, Proposal: &agentwire.PlanProposal{Summary: "Rename the issue",
			Changes: []agentwire.PlanChange{e4Rename(t, issue, "Renamed ferry work")}}})
	if err != nil || proposed.Status != http.StatusOK || proposed.Cut {
		t.Fatalf("store the plan: HTTP %d %s, %v", proposed.Status, proposed.Body, err)
	}
	worker.Close(clock.Real(), time.Now().Add(time.Second))
	plan := w.readPlan(t, path)
	var before string
	if err := w.db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1`, id).Scan(&before); err != nil {
		t.Fatal(err)
	}

	refused := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	requireRefused(t, refused, http.StatusServiceUnavailable, apicode.GoingChangesOff.Name())
	if kept := w.readPlan(t, path); kept.State != "waiting" || kept.Version != plan.Version || kept.Rows[0].State != "waiting" {
		t.Fatalf("the refused approval changed the plan: %+v", kept)
	}
	requireCommandRunState(t, w, id, before)

	rejected := dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", goingReviewInput{
		Decision: "reject", Plan: plan.Number, Version: plan.Version}, "")
	requireCommandStatus(t, "reject the plan nothing would carry out", rejected, http.StatusOK)
	requireCommandRunState(t, w, id, "stopped")
	e4IssueTitle(t, w.alice, issue, "", "Original ferry work")
}

func requireCommandRunState(t *testing.T, w commandWitness, id, want string) {
	t.Helper()
	var state string
	if err := w.db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1`, id).Scan(&state); err != nil || state != want {
		t.Fatalf("the run is %q (%v); want %q", state, err, want)
	}
}
