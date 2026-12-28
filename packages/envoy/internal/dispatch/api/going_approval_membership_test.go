package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const commandApproverSubject = "command-approver-subject"

func newRenewableCommandWitness(t *testing.T) (commandWitness, *oidctest.Issuer) {
	t.Helper()
	w := newCommandWitness(t)
	ctx := t.Context()
	const redirect = "https://dispatch.example/auth/callback"
	const domain = "d.example"
	issuer := oidctest.New(t)
	key := documentSocketSigningKey(t)
	issuer.Publish(key)
	issuer.EnableCodeFlow(key, "dispatch-client", "dispatch-secret", redirect)
	issuer.SignInAs(map[string]any{
		"sub": commandApproverSubject, "email": commandWitnessAlice, "email_verified": true, "hd": domain,
	})
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", domain, oidc.WithWaitArm(testwait.BoundArm(t)))
	authURL, err := flow.AuthURL(ctx, redirect, "state", "nonce")
	if err != nil {
		t.Fatalf("fixture: start issuer sign-in: %v", err)
	}
	code, _ := issuer.Authorize(t, authURL)
	signedIn, err := flow.Exchange(ctx, redirect, code, "nonce")
	if err != nil || signedIn.RefreshToken == "" {
		t.Fatalf("fixture: exchange for an issuer refresh token: %v", err)
	}
	person := w.server.deps.Identity.(identity.CookieIdentity)
	rule := identity.DomainRule{Domain: domain}
	person.Membership.SignIn, person.Membership.Rule = flow, rule
	if err := rule.WriteSignIn(ctx, person.Membership.People, commandWitnessAlice, signedIn.Claims.Subject, signedIn.RefreshToken, signedIn.Claims.Name); err != nil {
		t.Fatalf("fixture: record issuer sign-in: %v", err)
	}
	generation, found, err := person.Sessions.CurrentSessionGeneration(ctx, commandWitnessAlice)
	if err != nil || !found {
		t.Fatalf("fixture: read issuer sign-in generation: found=%t, err=%v", found, err)
	}
	w.aliceCookie, err = http.ParseSetCookie(auth.IssueSessionCookie(commandWitnessAlice, generation, person.SigningKey, false))
	if err != nil {
		t.Fatalf("fixture: issue browser cookie: %v", err)
	}
	w.alice = http.HandlerFunc(func(out http.ResponseWriter, r *http.Request) {
		r.AddCookie(w.aliceCookie)
		w.handler.ServeHTTP(out, r.WithContext(ctx))
	})
	return w, issuer
}

func TestCommandApprovalRenewsLapsedMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		tokenStarted      bool
		lapseAtClaim      bool
		endBeforeCall     bool
		outage            string
		inheritedPriority bool
	}{
		{name: "cookie_started", lapseAtClaim: true},
		{name: "ended_approver", tokenStarted: true, endBeforeCall: true},
		{name: "token_started_claim", tokenStarted: true, lapseAtClaim: true},
		{name: "token_started_call", tokenStarted: true},
		{name: "token_started_hidden_priority_clear", tokenStarted: true, lapseAtClaim: true, inheritedPriority: true},
		{name: "issuer_unavailable_at_claim", tokenStarted: true, lapseAtClaim: true, outage: "claim"},
		{name: "issuer_unavailable_at_call", tokenStarted: true, outage: "call"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, issuer := newRenewableCommandWitness(t)
			ctx := t.Context()
			person := w.server.deps.Identity.(identity.CookieIdentity)
			session, ok := auth.VerifySession(w.aliceCookie.Value, person.SigningKey)
			if !ok || session.Login != commandWitnessAlice || !session.Expires.After(time.Now()) {
				t.Fatal("fixture: the approver's cookie is not valid")
			}
			requireMembership := func(stage string, lapsed bool) {
				t.Helper()
				generation, found, err := person.Sessions.CurrentSessionGeneration(ctx, session.Login)
				if err != nil || !found || generation != session.Generation {
					t.Fatalf("%s: approver generation=%d, found=%t, err=%v; want %d", stage, generation, found, err, session.Generation)
				}
				member, found, err := person.Membership.People.Membership(ctx, session.Login)
				if err != nil || !found || member.Subject != commandApproverSubject || member.RefreshToken == "" || !member.Confirmed {
					t.Fatalf("%s: missing the approver's confirmed subject or refresh token: found=%t, err=%v", stage, found, err)
				}
				if (member.ConfirmedAge >= identity.MembershipMaxAge) != lapsed {
					t.Fatalf("%s: membership age=%s, want lapsed=%t", stage, member.ConfirmedAge, lapsed)
				}
			}
			lapse := func(stage string) {
				t.Helper()
				tag, err := w.db.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, session.Login)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("fixture: age the confirmation %s: updated %d rows, err=%v", stage, tag.RowsAffected(), err)
				}
				requireMembership("fixture: "+stage, true)
			}
			requireMembership("fixture: before approval", false)

			const original, revised = "Original ferry timetable", "Approved ferry timetable"
			var issue string
			var priorityFixture goingPriorityFixture
			if tc.inheritedPriority {
				priorityFixture = newGoingPriorityFixture(t, w, true)
				issue = priorityFixture.target
			} else {
				issue = createTestIssue(t, w.alice, commandWitnessProject, original)
			}
			before := w.issues(t)
			input := goingRunInput{Words: "Rename the ferry timetable"}
			var started string
			wantGrant := "sign_in"
			var token agentTokenResponse
			if tc.tokenStarted {
				var scopes []string
				if tc.inheritedPriority {
					scopes = []string{model.ScopePerson}
				}
				token = mintPersonalToken(t, w.alice, "", "command starter", scopes)
				if token.Token == "" || token.ID == "" {
					t.Fatal("fixture: mint returned no personal token")
				}
				res := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, input, token.Token)
				requireCommandStatus(t, "fixture: start a run with the personal token", res, http.StatusCreated)
				started = decodeBody[struct{ ID string }](t, res).ID
				wantGrant = "token"
			} else {
				res := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
				requireCommandStatus(t, "fixture: start a run in the browser", res, http.StatusCreated)
				started = decodeBody[struct{ ID string }](t, res).ID
			}
			var grant, tokenID string
			if err := w.db.Pool.QueryRow(ctx, `select kind, coalesce(token_id::text, '') from going_run_grants where run_id = $1`, started).Scan(&grant, &tokenID); err != nil || grant != wantGrant || tokenID != token.ID {
				t.Fatalf("fixture: run grant = %q, token match=%t, err=%v; want %q", grant, tokenID == token.ID, err, wantGrant)
			}
			change := e4Rename(t, issue, revised)
			if tc.inheritedPriority {
				change = priorityFixture.change(t, "clear")
			}
			client, proposal := e4Lease(t, w.server, started)
			proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{change}}
			answer, err := client.Call(ctx, proposal)
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("fixture: propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := commandBarRuns + "/" + started
			plan := w.readPlan(t, path)
			if plan.State != "waiting" || len(plan.Rows) != 1 || plan.Number != 1 {
				t.Fatalf("fixture: want one waiting row on the first plan, got %+v", plan)
			}
			tick := commandTick{Row: 0, Tick: true}
			if tc.tokenStarted {
				res := agentRequest(t, w.handler, http.MethodPut, path+"/plan-review", map[string]any{
					"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{tick},
				}, token.Token)
				requireRefused(t, res, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
			}
			approved := w.review(t, path, plan, tick)
			requireCommandStatus(t, "fixture: approve the rename in the browser", approved, http.StatusOK)
			if saved := decodeBody[goingplan.Plan](t, approved); saved.State != "approved" || len(saved.Rows) != 1 || saved.Rows[0].State != "approved" {
				t.Fatalf("fixture: browser review did not approve row 0: %s", approved.Body)
			}
			w.unchanged(t, before)

			refreshes := issuer.Refreshes()
			if tc.lapseAtClaim {
				lapse("after approval, before claim")
				refreshes++
			}
			requireUnavailable := func(stage string, err error) {
				t.Helper()
				var refusal *agentwire.Error
				if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeSignInUnavailable {
					t.Fatalf("%s: got %v, want temporary sign-in refusal", stage, err)
				}
				if got := issuer.Refreshes(); got != refreshes {
					t.Fatalf("%s: issuer got %d attempts before recovery, want %d", stage, got, refreshes)
				}
				refreshes++
				requireMembership(stage, true)
				w.unchanged(t, before)
			}
			if tc.outage == "claim" {
				issuer.FailToken(http.StatusServiceUnavailable, "")
				claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "unavailable-issuer"})
				requireUnavailable("claim during an issuer outage", err)
				if claim.Run != nil {
					t.Fatal("claim released approved rows during an issuer outage")
				}
				issuer.FailToken(0, "")
			}
			run, step := claimCommandRows(t, client, started, []int{0})
			wantRow := agentwire.PlanRow{Plan: 1, Row: 0}
			row := run.Rows[0]
			if row.PlanRow != wantRow || row.Tool != change.Tool || !goingplan.SameValue(row.Arguments, change.Arguments) {
				t.Fatalf("claim returned the wrong row for the rename: %+v", row)
			}
			requireMembership("after claim", false)
			if got := issuer.Refreshes(); got != refreshes {
				t.Fatalf("after claim: issuer got %d refreshes, want %d", got, refreshes)
			}
			if tc.endBeforeCall {
				if err := person.Sessions.RevokeSessions(ctx, session.Login); err != nil {
					t.Fatalf("fixture: end the approver's session: %v", err)
				}
			} else {
				lapse("after claim, before the approved call")
				refreshes++
			}
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &wantRow, Tool: change.Tool, Arguments: change.Arguments}
			if tc.outage == "call" {
				issuer.FailToken(http.StatusServiceUnavailable, "")
				_, err := client.Call(ctx, call)
				requireUnavailable("approved call during an issuer outage", err)
				issuer.FailToken(0, "")
			}
			result, err := client.Call(ctx, call)
			if tc.endBeforeCall {
				var refusal *agentwire.Error
				if !errors.As(err, &refusal) || (refusal.Code != agentwire.CodeWriteNotApproved &&
					(refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != "SESSION_ENDED")) {
					t.Fatalf("approved call after the approver signed out: HTTP %d %s, err=%v; want sign-in refusal", result.Status, result.Body, err)
				}
				w.unchanged(t, before)
				return
			}
			if err != nil || result.Status != http.StatusOK || result.Cut {
				t.Fatalf("approved call with renewable membership: HTTP %d %s, err=%v; issuer got %d refreshes, want %d and a successful rename",
					result.Status, result.Body, err, issuer.Refreshes(), refreshes)
			}
			if got := issuer.Refreshes(); got != refreshes {
				t.Fatalf("after the approved call: issuer got %d refreshes, want %d", got, refreshes)
			}
			requireMembership("after the approved call", false)
			var title string
			if err := w.db.Pool.QueryRow(ctx, `select title from issues where key = $1`, issue).Scan(&title); err != nil || title != revised {
				t.Fatalf("approved call wrote title %q, want %q: %v", title, revised, err)
			}
			if tc.inheritedPriority {
				res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+issue, nil, "")
				requireCommandStatus(t, "read the approved priority clear", res, http.StatusOK)
				got := decodeBody[model.Issue](t, res)
				if got.Priority != nil || got.ResolvedPriority == nil || *got.ResolvedPriority != 1 || got.PriorityFrom != nil {
					t.Fatalf("the approved clear lost its hidden-source inherited priority: %s", res.Body)
				}
			}
		})
	}
}

func TestCommandApprovalTransfersOnlyAfterExplicitSignIn(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"before", "scope_removed", "expired_during_approval", "after"} {
		t.Run(stage, func(t *testing.T) {
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "First")
			token := mintPersonalToken(t, w.alice, "", "command starter", nil)
			created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "Rename the chart"}, token.Token)
			id := s7CreatedRun(t, created)
			client, request := e4Lease(t, w.server, id)
			request.Proposal = &agentwire.PlanProposal{Summary: "Rename", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Second")}}
			if _, err := client.Call(t.Context(), request); err != nil {
				t.Fatal(err)
			}
			path := commandBarRuns + "/" + id
			plan := w.readPlan(t, path)
			revoke := func() {
				tag, err := w.db.Pool.Exec(t.Context(), `update agent_tokens set revoked_at = clock_timestamp() where id=$1`, token.ID)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("revoke the starting token: %s %v", tag, err)
				}
			}
			switch stage {
			case "before":
				revoke()
			case "scope_removed":
				reduced := dispatchRequest(t, w.alice, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.ID, map[string]any{"scopes": []string{}}, "")
				requireCommandStatus(t, "remove the person scope", reduced, http.StatusOK)
			case "expired_during_approval":
				ctx := t.Context()
				s7Exec(t, w.db, `update agent_tokens set expires_at=clock_timestamp()+interval '2 seconds' where id=$1`, token.ID)
				holder, err := w.db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer holder.Rollback(ctx)
				if _, err := holder.Exec(ctx, `select generation from user_sessions where login=$1 for update`, commandWitnessAlice); err != nil {
					t.Fatal(err)
				}
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() { done <- w.review(t, path, plan, commandTick{Row: 0, Tick: true}) }()
				storetest.WaitForLockWaiters(t, holder, 1)
				if _, err := holder.Exec(ctx, `select pg_sleep_until(expires_at) from agent_tokens where id=$1`, token.ID); err != nil {
					t.Fatal(err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				requireCommandStatus(t, "starting token expired before transfer", awaitResponse(t, done), http.StatusConflict)
				e4IssueTitle(t, w.alice, issue, "", "First")
				return
			}
			res := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
			if stage != "after" {
				requireCommandStatus(t, "an invalid token cannot be promoted", res, http.StatusConflict)
				e4IssueTitle(t, w.alice, issue, "", "First")
				return
			}
			requireCommandStatus(t, "approve the still-valid token's proposal", res, http.StatusOK)
			revoke()
			applyCommandRows(t, client, id, []int{0})
			e4IssueTitle(t, w.alice, issue, "", "Second")
		})
	}
}

func TestCommandApprovalReadFaultAllowsRetry(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"claim", "call"} {
		t.Run(stage, func(t *testing.T) {
			w, _ := newRenewableCommandWitness(t)
			ctx := t.Context()
			const revised = "Approved ferry timetable"
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
			before := w.issues(t)
			token := mintPersonalToken(t, w.alice, "", "command starter", nil)
			input := goingRunInput{Words: "Rename the ferry timetable"}
			created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, input, token.Token)
			requireCommandStatus(t, "start token-origin run", created, http.StatusCreated)
			id := decodeBody[struct{ ID string }](t, created).ID
			client, proposal := e4Lease(t, w.server, id)
			change := e4Rename(t, issue, revised)
			proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{change}}
			answer, err := client.Call(ctx, proposal)
			if err != nil || answer.Status != http.StatusOK || answer.Cut {
				t.Fatalf("propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
			}
			path := commandBarRuns + "/" + id
			reviewed := w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true})
			requireCommandStatus(t, "approve with the signed browser session", reviewed, http.StatusOK)
			approved := decodeBody[goingplan.Plan](t, reviewed)
			if approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
				t.Fatalf("review did not approve the rename: %s", reviewed.Body)
			}
			w.unchanged(t, before)

			requireRun := func(wantState, wantLease string) {
				t.Helper()
				var state, lease, login string
				var transferred bool
				err := w.db.Pool.QueryRow(ctx, `select r.state, coalesce(r.lease_token::text, ''), g.login,
					g.kind='sign_in' and g.token_id is null and g.generation=p.approver_generation
					and g.expires_at=p.approver_expires_at
					from going_runs r join going_run_grants g on g.run_id = r.id
					join going_plans p on p.run_id=r.id and p.plan=$2 where r.id=$1`, id, approved.Number).
					Scan(&state, &lease, &login, &transferred)
				if err != nil {
					t.Fatalf("read the approved run and its current grant: %v", err)
				}
				if state != wantState || lease != wantLease || login != commandWitnessAlice || !transferred {
					t.Fatalf("run state=%q (want %q), lease matches=%t, owner=%q, grant matches approval=%t",
						state, wantState, lease == wantLease, login, transferred)
				}
			}
			claimRow := func() agentwire.CallRequest {
				t.Helper()
				run, step := claimCommandRows(t, client, id, []int{0})
				wanted := agentwire.PlanRow{Plan: approved.Number, Row: 0}
				row := run.Rows[0]
				if row.PlanRow != wanted || row.Tool != change.Tool || !goingplan.SameValue(row.Arguments, change.Arguments) {
					t.Fatalf("worker got a different row from the approved rename: %+v", row)
				}
				return agentwire.CallRequest{Run: id, LeaseToken: run.LeaseToken, Step: step, Call: 1,
					Kind: agentwire.KindRoute, Row: &wanted, Tool: row.Tool, Arguments: row.Arguments}
			}
			requireRun("queued", "")
			var call agentwire.CallRequest
			if stage == "call" {
				call = claimRow()
				requireRun("working", call.LeaseToken)
			}

			seedExec(t, w.db, "hide the approval generation column",
				`alter table going_plans rename column approver_generation to approver_generation_unreadable`)
			var generation int64
			var pgErr *pgconn.PgError
			if err := w.db.Pool.QueryRow(ctx, `select approver_generation from going_plans where run_id = $1`, id).
				Scan(&generation); !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.UndefinedColumn {
				t.Fatalf("planted approval read did not return a PostgreSQL undefined-column error: %v", err)
			}
			var fault error
			if stage == "claim" {
				claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "approval-read-fault"})
				fault = err
				if claim.Run != nil {
					t.Error("worker received approved rows while the approval could not be read")
				}
			} else {
				_, fault = client.Call(ctx, call)
			}
			seedExec(t, w.db, "restore the approval generation column",
				`alter table going_plans rename column approver_generation_unreadable to approver_generation`)
			var refusal *agentwire.Error
			if !errors.As(fault, &refusal) || refusal.Code != agentwire.CodeCallFailed {
				t.Errorf("%s during a PostgreSQL approval read fault: got %v, want %s", stage, fault, agentwire.CodeCallFailed)
			}
			w.unchanged(t, before)
			saved := w.readPlan(t, path)
			if saved.Number != approved.Number || saved.Version != approved.Version || saved.State != "approved" ||
				len(saved.Rows) != 1 || saved.Rows[0].State != "approved" {
				t.Fatalf("%s fault changed the recorded approval: %+v", stage, saved)
			}
			if stage == "claim" {
				requireRun("queued", "")
				call = claimRow()
			} else {
				requireRun("working", call.LeaseToken)
			}
			result, err := client.Call(ctx, call)
			if err != nil || result.Status != http.StatusOK || result.Cut {
				t.Fatalf("execute the original approved rename after %s retry: HTTP %d %s, %v", stage, result.Status, result.Body, err)
			}
			var title string
			if err := w.db.Pool.QueryRow(ctx, `select title from issues where key = $1`, issue).Scan(&title); err != nil || title != revised {
				t.Fatalf("retried call wrote title %q, want %q: %v", title, revised, err)
			}
		})
	}
}
