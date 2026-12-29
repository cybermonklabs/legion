package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandApproverSubject  = "command-approver-subject"
	commandApproverRedirect = "https://dispatch.example/auth/callback"
)

func newRenewableCommandWitness(t *testing.T) (commandWitness, *oidctest.Issuer) {
	t.Helper()
	w := newCommandWitness(t)
	ctx := t.Context()
	const domain = "d.example"
	issuer := oidctest.New(t)
	key := documentSocketSigningKey(t)
	issuer.Publish(key)
	issuer.EnableCodeFlow(key, "dispatch-client", "dispatch-secret", commandApproverRedirect)
	issuer.SignInByDefault(map[string]any{
		"sub": commandApproverSubject, "email": commandWitnessAlice, "email_verified": true, "hd": domain,
	})
	flow := oidc.NewCodeFlow(issuer.URL(), "dispatch-client", "dispatch-secret", domain, oidc.WithWaitArm(testwait.BoundArm(t)))
	signedIn := signInWithIssuer(t, issuer, flow)
	person := w.server.deps.Identity.(identity.CookieIdentity)
	rule := identity.DomainRule{Domain: domain}
	person.Membership.SignIn, person.Membership.Rule = &hookedFlow{CodeFlow: flow}, rule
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

func signInWithIssuer(t *testing.T, issuer *oidctest.Issuer, flow *oidc.CodeFlow) oidc.Session {
	t.Helper()
	authURL, err := flow.AuthURL(t.Context(), commandApproverRedirect, "state", "nonce")
	if err != nil {
		t.Fatalf("fixture: start issuer sign-in: %v", err)
	}
	code, _ := issuer.Authorize(t, authURL)
	signedIn, err := flow.Exchange(t.Context(), commandApproverRedirect, code, "nonce")
	if err != nil || signedIn.RefreshToken == "" {
		t.Fatalf("fixture: exchange for an issuer refresh token: %v", err)
	}
	return signedIn
}

type hookedFlow struct {
	*oidc.CodeFlow
	beforeRefresh atomic.Pointer[func()]
}

func (f *hookedFlow) Refresh(ctx context.Context, refreshToken string) (oidc.Session, error) {
	if before := f.beforeRefresh.Swap(nil); before != nil {
		(*before)()
	}
	return f.CodeFlow.Refresh(ctx, refreshToken)
}

func TestCommandApprovalRenewsLapsedMembership(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		tokenStarted  bool
		lapseAtClaim  bool
		endBeforeCall bool
		outage        string
		signsInAgain  string
		againLapsed   bool
	}{
		{name: "cookie_started", lapseAtClaim: true},
		{name: "ended_approver", tokenStarted: true, endBeforeCall: true},
		{name: "token_started_claim", tokenStarted: true, lapseAtClaim: true},
		{name: "token_started_call", tokenStarted: true},
		{name: "issuer_unavailable_at_claim", tokenStarted: true, lapseAtClaim: true, outage: "claim"},
		{name: "issuer_unavailable_at_call", tokenStarted: true, outage: "call"},
		{name: "signs_in_again_at_cookie_started_claim", lapseAtClaim: true, signsInAgain: "claim"},
		{name: "signs_in_again_at_token_started_claim", tokenStarted: true, lapseAtClaim: true, signsInAgain: "claim"},
		{name: "signs_in_again_at_call", tokenStarted: true, signsInAgain: "call"},
		{name: "newer_sign_in_lapsed_at_claim", tokenStarted: true, lapseAtClaim: true, signsInAgain: "claim", againLapsed: true},
		{name: "newer_sign_in_lapsed_at_call", tokenStarted: true, signsInAgain: "call", againLapsed: true},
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
			age := func() error {
				tag, err := w.db.Pool.Exec(ctx, `update people set confirmed_at = now() - interval '2 hours' where email = $1`, session.Login)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("age the confirmation: updated %d rows, err=%w", tag.RowsAffected(), err)
				}
				return nil
			}
			lapse := func(stage string) {
				t.Helper()
				if err := age(); err != nil {
					t.Fatalf("fixture: %s: %v", stage, err)
				}
				requireMembership("fixture: "+stage, true)
			}
			requireMembership("fixture: before approval", false)

			const original, revised = "Original ferry timetable", "Approved ferry timetable"
			issue := createTestIssue(t, w.alice, commandWitnessProject, original)
			before := w.issues(t)
			input := goingRunInput{Words: "Rename the ferry timetable"}
			var started string
			wantGrant := "sign_in"
			var token agentTokenResponse
			if tc.tokenStarted {
				token = mintPersonalToken(t, w.alice, "", "command starter", nil)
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
			signInAgainDuringTheRefresh := func() {
				t.Helper()
				flow := person.Membership.SignIn.(*hookedFlow)
				issuer.RevokeGrants()
				again := signInWithIssuer(t, issuer, flow.CodeFlow)
				signInAgain := func() {
					if err := person.Membership.Rule.WriteSignIn(ctx, person.Membership.People, session.Login, again.Claims.Subject, again.RefreshToken, again.Claims.Name); err != nil {
						t.Errorf("fixture: record the newer sign-in: %v", err)
					}
					if tc.againLapsed {
						if err := age(); err != nil {
							t.Errorf("fixture: the newer sign-in: %v", err)
						}
					}
				}
				flow.beforeRefresh.Store(&signInAgain)
			}
			if tc.outage == "claim" {
				issuer.FailToken(http.StatusServiceUnavailable, "")
				claim, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "unavailable-issuer"})
				requireUnavailable("claim during an issuer outage", err)
				if claim.Run != nil {
					t.Fatal("claim released approved rows during an issuer outage")
				}
				issuer.FailToken(0, "")
				seedExec(t, w.db, "the hold passes", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, started)
			}
			if tc.signsInAgain == "claim" {
				signInAgainDuringTheRefresh()
				if tc.againLapsed {
					_, err := client.Claim(ctx, agentwire.ClaimRequest{Instance: "newer-sign-in"})
					requireUnavailable("claim whose newer sign-in is due for a refresh too", err)
					seedExec(t, w.db, "the hold passes", `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, started)
				}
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
			if tc.signsInAgain == "call" {
				signInAgainDuringTheRefresh()
				if tc.againLapsed {
					_, err := client.Call(ctx, call)
					requireUnavailable("approved call whose newer sign-in is due for a refresh too", err)
				}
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
		})
	}
}

// proposeByToken proposes a rename in a run that a personal token started, so the run's credential is
// that token and only the check of the reviewer's own sign-in reads a session.
func (w commandWitness) proposeByToken(t *testing.T) (string, goingplan.Plan, agentwire.Client) {
	t.Helper()
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
	token := mintPersonalToken(t, w.alice, "", "command starter", nil)
	input := goingRunInput{Words: "Rename the ferry timetable"}
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, input, token.Token)
	requireCommandStatus(t, "start a run with the personal token", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, proposal := e4Lease(t, w.server, id)
	proposal.Proposal = &agentwire.PlanProposal{Summary: input.Words, Changes: []agentwire.PlanChange{e4Rename(t, issue, "Approved ferry timetable")}}
	if answer, err := client.Call(t.Context(), proposal); err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the rename: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	path := commandBarRuns + "/" + id
	return path, w.readPlan(t, path), client
}

func (w commandWitness) approveUnderKey(t *testing.T, path string, plan goingplan.Plan, key string) *httptest.ResponseRecorder {
	t.Helper()
	req := newDispatchRequest(t, http.MethodPut, path+"/plan-review", map[string]any{
		"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
	}, "")
	req.Header.Set(contracts.IdempotencyKeyHeader, key)
	res := httptest.NewRecorder()
	w.alice.ServeHTTP(res, req)
	return res
}

// restingFault fails nothing until it is armed. A server whose agent listener runs must hold it from
// before the listener starts, since the listener reads the server's store on goroutines of its own.
type restingFault struct {
	failingStatement
	armed atomic.Bool
	once  bool
}

func (f *restingFault) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !f.armed.Load() || f.once && f.failed.Load() > 0 {
		return ctx
	}
	return f.failingStatement.TraceQueryStart(ctx, conn, data)
}

func TestAKeyedPlanReviewWhoseCredentialReadFailsLandsOnceThroughARetry(t *testing.T) {
	t.Parallel()
	const runCredential, session = "from going_run_grants", "select generation from user_sessions"
	for _, tc := range []struct {
		name, marker string
		passes       int32
	}{
		{"the_runs_credential_before_the_review", runCredential, 0},
		{"the_runs_credential_after_the_review", runCredential, 1},
		{"the_reviewers_sign_in", session, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			fault := &restingFault{failingStatement: failingStatement{marker: tc.marker, passes: tc.passes}}
			w.server.deps.Store = storetest.TracedStore(t, w.db, fault)
			path, plan, client := w.proposeByToken(t)
			records := func() (reviews, frames int64) {
				t.Helper()
				return countRows(t, w.db, `select count(*) from going_run_steps where run_id = $1::uuid and kind = 'person'`, plan.Run),
					countRows(t, w.db, `select count(*) from going_run_events where run_id = $1::uuid`, plan.Run)
			}
			reviews, frames := records()

			fault.armed.Store(true)
			broken := w.approveUnderKey(t, path, plan, "approve-after-a-failed-read")
			fault.armed.Store(false)
			if got := fault.failed.Load(); got != 1 {
				t.Fatalf("the review met %d failed reads, want 1: HTTP %d %s", got, broken.Code, broken.Body)
			}
			if broken.Code != http.StatusInternalServerError {
				t.Errorf("the review whose read failed: HTTP %d %s, want 500", broken.Code, broken.Body)
			}
			if left := w.readPlan(t, path); left.State != "waiting" || left.Version != plan.Version {
				t.Fatalf("the failed review left the plan %s at %s, want it waiting at %s", left.State, left.Version, plan.Version)
			}
			again := w.approveUnderKey(t, path, plan, "approve-after-a-failed-read")
			if again.Code != http.StatusOK || replayed(again) {
				t.Fatalf("the same review sent again under its key: HTTP %d %s (replayed=%t), want 200 run", again.Code, again.Body, replayed(again))
			}
			if approved := decodeBody[goingplan.Plan](t, again); approved.State != "approved" || len(approved.Rows) != 1 || approved.Rows[0].State != "approved" {
				t.Fatalf("the retry did not approve the row: %s", again.Body)
			}
			if gotReviews, gotFrames := records(); gotReviews != reviews+1 || gotFrames != frames+1 {
				t.Errorf("both tries left %d records of a review and %d frames, want one more than %d and %d", gotReviews, gotFrames, reviews, frames)
			}
			claimCommandRows(t, client, plan.Run, []int{0})
		})
	}
}

func TestAKeyedPlanReviewOfARunWhoseCredentialEndedIsKept(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, end, state string
		status           int
	}{
		{"its_token_is_revoked", `update agent_tokens set revoked_at = now()
			where id = (select token_id from going_run_grants where run_id = $1::uuid)`, "approved", http.StatusOK},
		{"the_run_holds_none", `delete from going_run_grants where run_id = $1::uuid`, "waiting", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			path, plan, _ := w.proposeByToken(t)
			seedExec(t, w.db, "end the run's credential", tc.end, plan.Run)
			first := w.approveUnderKey(t, path, plan, "approve-with-an-ended-credential")
			requireCommandStatus(t, "review a run whose credential ended", first, tc.status)
			if code, _ := refusalOf(t, first); tc.status == http.StatusConflict && code != apicode.GoingPlanChanged.Name() {
				t.Fatalf("a review of a run that holds no credential answered %s, want %s", first.Body, apicode.GoingPlanChanged.Name())
			}
			again := w.approveUnderKey(t, path, plan, "approve-with-an-ended-credential")
			if again.Code != tc.status || !replayed(again) || !bytes.Equal(again.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("the review sent again under its key: HTTP %d %s (replayed=%t), want its first answer replayed", again.Code, again.Body, replayed(again))
			}
			if left := w.readPlan(t, path); left.State != tc.state {
				t.Fatalf("the review left the plan %s, want it %s", left.State, tc.state)
			}
		})
	}
}

func TestAWorkersApprovedCallWhoseSignInReadFailsCanRunAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		passes int32
		writes int
	}{{"before_the_write", 2, 0}, {"in_the_write", 6, 1}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			fault := &restingFault{failingStatement: failingStatement{marker: "select generation from user_sessions", passes: tc.passes}, once: true}
			w.server.deps.Store = storetest.TracedStore(t, w.db, fault)
			path, plan, client := w.proposeByToken(t)
			requireCommandStatus(t, "approve the row", w.approveUnderKey(t, path, plan, "approve"), http.StatusOK)
			run, step := claimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			before := w.issues(t)
			answers := w.recordWrites()
			fault.armed.Store(true)
			answer, err := client.Call(t.Context(), call)
			fault.armed.Store(false)
			if got := fault.failed.Load(); got != 1 {
				t.Fatalf("the call met %d failed reads, want 1: HTTP %d %s, %v", got, answer.Status, answer.Body, err)
			}
			if told := answers(); len(told) != tc.writes {
				t.Fatalf("the call whose read failed reached the write route with %q, want %d writes", told, tc.writes)
			}
			w.unchanged(t, before)
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeCallFailed {
				t.Errorf("the call whose read failed: HTTP %d %s, %v; want %s", answer.Status, answer.Body, err, agentwire.CodeCallFailed)
			}
			again, err := client.Call(t.Context(), call)
			if err != nil || again.Status != http.StatusOK {
				t.Errorf("the same call again: HTTP %d %s, %v; want 200", again.Status, again.Body, err)
			}
		})
	}
}

// lapsingStatement runs lapse before the at-th statement holding marker once it is armed.
type lapsingStatement struct {
	marker string
	at     int32
	seen   atomic.Int32
	armed  atomic.Bool
	lapse  func()
}

func (l *lapsingStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if l.armed.Load() && strings.Contains(data.SQL, l.marker) && l.seen.Add(1) == l.at {
		l.lapse()
	}
	return ctx
}

func (*lapsingStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnApprovedCallWhoseApproverLapsesAfterItsRenewWaitsForTheSignIn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		outage bool
	}{{"the_issuer_confirms_at_the_end", false}, {"the_issuer_is_down_after_the_renew", true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, issuer := newRenewableCommandWitness(t)
			lapse := &lapsingStatement{marker: "select p.approver_kind", at: 2}
			lapse.lapse = func() {
				if _, err := w.db.Pool.Exec(context.WithoutCancel(t.Context()), `update people set confirmed_at = now() - interval '2 hours' where email = $1`, commandWitnessAlice); err != nil {
					t.Errorf("lapse the approver's membership: %v", err)
				}
				if tc.outage {
					issuer.FailToken(http.StatusServiceUnavailable, "")
				}
			}
			w.server.deps.Store = storetest.TracedStore(t, w.db, lapse)
			path, plan, client := w.proposeByToken(t)
			requireCommandStatus(t, "approve the row", w.approveUnderKey(t, path, plan, "approve"), http.StatusOK)
			run, step := claimCommandRows(t, client, plan.Run, []int{0})
			row := run.Rows[0]
			call := agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
			refreshes := issuer.Refreshes()
			lapse.armed.Store(true)
			answer, err := client.Call(t.Context(), call)
			lapse.armed.Store(false)
			issuer.FailToken(0, "")
			if got := lapse.seen.Load(); got < 2 {
				t.Fatalf("the call read the approval %d times, want the renewal and the check in the write", got)
			}
			var refusal *agentwire.Error
			if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeSignInUnavailable {
				t.Fatalf("the call whose approver lapsed after its renewal: HTTP %d %s, %v; want %s", answer.Status, answer.Body, err, agentwire.CodeSignInUnavailable)
			}
			if got := issuer.Refreshes(); got != refreshes+1 && !tc.outage {
				t.Fatalf("the issuer was asked %d times after the lapse, want once, by the check of the run's grant after the call", got-refreshes)
			}
			e4IssueTitle(t, w.alice, plan.Rows[0].Item, "", "Original ferry timetable")
			again, err := client.Call(t.Context(), call)
			if err != nil || again.Status != http.StatusOK {
				t.Fatalf("the same call once the issuer confirms the approver: HTTP %d %s, %v; want 200", again.Status, again.Body, err)
			}
			e4IssueTitle(t, w.alice, plan.Rows[0].Item, "", "Approved ferry timetable")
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
				var state, lease, kind, login, tokenID string
				err := w.db.Pool.QueryRow(ctx, `select r.state, coalesce(r.lease_token::text, ''),
					g.kind, g.login, coalesce(g.token_id::text, '')
					from going_runs r join going_run_grants g on g.run_id = r.id where r.id = $1`, id).
					Scan(&state, &lease, &kind, &login, &tokenID)
				if err != nil {
					t.Fatalf("read run and its grant: %v", err)
				}
				if state != wantState || lease != wantLease || kind != goingGrantSignIn || login != commandWitnessAlice || tokenID != "" {
					t.Fatalf("run state=%q (want %q), lease matches=%t, grant=%q, owner=%q, token=%q; want the approver's sign-in",
						state, wantState, lease == wantLease, kind, login, tokenID)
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

var (
	signInPoolKeyOnce sync.Once
	signInPoolKey     *oidctest.Key
)

func documentSocketSigningKey(t *testing.T) *oidctest.Key {
	t.Helper()
	signInPoolKeyOnce.Do(func() { signInPoolKey = oidctest.NewKey(t, "signing-key") })
	if signInPoolKey == nil {
		t.Fatal("the sign-in pool's signing key was never generated: the rig that generated it failed first")
	}
	return signInPoolKey
}
