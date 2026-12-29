package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type grantEnd struct {
	reason string
	end    func(t *testing.T, w commandWitness, run string)
}

var (
	signOutDuringTheRun = grantEnd{goingGrantSessionEnded, func(t *testing.T, w commandWitness, _ string) {
		t.Helper()
		if err := w.server.deps.Identity.(identity.CookieIdentity).Sessions.RevokeSessions(t.Context(), commandWitnessAlice); err != nil {
			t.Fatalf("sign the person out: %v", err)
		}
	}}
	signInPastItsExpiry = grantEnd{goingGrantSignInExpired, func(t *testing.T, w commandWitness, run string) {
		t.Helper()
		var seconds int64
		if err := w.db.Pool.QueryRow(t.Context(), `select extract(epoch from expires_at - granted_at)::bigint
			from going_run_grants where run_id = $1::uuid and kind = 'sign_in'`, run).Scan(&seconds); err != nil {
			t.Fatalf("read the run's sign-in grant: %v", err)
		}
		if seconds > auth.SessionMaxAgeSeconds || seconds < auth.SessionMaxAgeSeconds-60 {
			t.Fatalf("the run's sign-in grant lasts %d seconds from its grant, want the sign-in's %d", seconds, auth.SessionMaxAgeSeconds)
		}
		seedExec(t, w.db, "let the sign-in's 30 days pass", `update going_run_grants
			set expires_at = expires_at - make_interval(secs => $2) where run_id = $1::uuid`, run, auth.SessionMaxAgeSeconds+60)
	}}
	revokeTheRunsToken = grantEnd{goingGrantTokenRevoked, func(t *testing.T, w commandWitness, run string) {
		t.Helper()
		seedExec(t, w.db, "revoke the run's personal token", `update agent_tokens set revoked_at = now()
			where id = (select token_id from going_run_grants where run_id = $1::uuid)`, run)
	}}
)

// TestTheGrantIsCheckedAtEachCall: each call of a run is checked as the person's own request
// would be. When the person signs out, when the sign-in passes its 30 days, or when the run's
// personal token is revoked, the run's next read or write is refused and the run stops with
// that reason.
func TestTheGrantIsCheckedAtEachCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		token bool
		end   grantEnd
	}{
		{"the_person_signs_out_before_the_next_read", false, signOutDuringTheRun},
		{"the_sign_in_passes_its_30_days_before_the_next_read", false, signInPastItsExpiry},
		{"the_runs_personal_token_is_revoked_before_the_next_read", true, revokeTheRunsToken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			input := goingRunInput{Words: "rename " + issue, Line: "do"}
			var started *httptest.ResponseRecorder
			var token string
			if tc.token {
				token = personalTokenOwnedBy(t, w.db, commandWitnessAlice, model.ScopePerson)
				started = agentRequest(t, w.handler, http.MethodPost, commandBarRuns, input, token)
			} else {
				started = dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
			}
			requireCommandStatus(t, "start the run", started, http.StatusCreated)
			path := commandBarRuns + "/" + decodeBody[struct{ ID string }](t, started).ID
			planner, run := w.plannerClaims(t, time.Hour)
			work := &changeWork{a: planner, run: run}
			if _, found, err := work.Issue(ctx, issue); err != nil || !found {
				t.Fatalf("the run's read while its grant stands: found %t, %v", found, err)
			}
			if tc.token {
				refused := agentRequest(t, w.handler, http.MethodPut, path+"/plan-review",
					map[string]any{"decision": "approve", "plan": 1, "version": "v", "rows": []commandTick{{Row: 0, Tick: true}}}, token)
				requireRefused(t, refused, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				if got, want := refused.Header().Get("WWW-Authenticate"), insufficientScopeChallenge(model.ScopeApprove); got != want {
					t.Fatalf("the run's token without the approve scope was refused with the challenge %q, want %q", got, want)
				}
			}

			tc.end.end(t, w, run.ID)
			_, _, err := work.Issue(ctx, issue)
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != tc.end.reason {
				t.Fatalf("the run's next read answered %v, want %s %s", err, agentwire.CodeGrantEnded, tc.end.reason)
			}
			planner.workChange(ctx, plannerWitness, run)
			requireRunStopped(t, w, run.ID, tc.end.reason)
		})
	}
	for _, tc := range []struct {
		name string
		end  grantEnd
	}{
		{"the_person_signs_out_before_the_next_write", signOutDuringTheRun},
		{"the_sign_in_passes_its_30_days_before_the_next_write", signInPastItsExpiry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			w.approveClose(t, issue)
			before := w.issues(t)
			answers := w.recordWrites()
			planner, run := w.plannerClaims(t, time.Hour)
			tc.end.end(t, w, run.ID)
			planner.workChange(ctx, plannerWitness, run)
			if told := answers(); len(told) != 0 {
				t.Fatalf("the run's next write reached the write route with %q after its grant ended, want none", told)
			}
			w.unchanged(t, before)
			var row string
			if err := w.db.Pool.QueryRow(ctx, `select state from going_plan_rows where run_id = $1::uuid and plan = 1 and row = 0`,
				run.ID).Scan(&row); err != nil || row != "approved" {
				t.Fatalf("the change is %q after its grant ended, %v; want it approved and unwritten", row, err)
			}
			requireRunStopped(t, w, run.ID, tc.end.reason)
		})
	}
}

func requireRunStopped(t *testing.T, w commandWitness, run, reason string) {
	t.Helper()
	var state, stopped string
	var landings int
	if err := w.db.Pool.QueryRow(t.Context(), `select r.state, coalesce(r.stop_reason, ''),
		(select count(*) from going_plan_landings where run_id = r.id)
		from going_runs r where r.id = $1::uuid`, run).Scan(&state, &stopped, &landings); err != nil {
		t.Fatal(err)
	}
	if state != "stopped" || stopped != reason || landings != 0 {
		t.Fatalf("the run is %s %q with %d landings, want it stopped %s with none", state, stopped, landings, reason)
	}
}
