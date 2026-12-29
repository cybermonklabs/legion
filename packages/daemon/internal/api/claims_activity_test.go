package api

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type storedActivity struct {
	at         time.Time
	background bool
	kinds      string
	reminder   time.Time
}

func readActivity(t *testing.T, h *harness, token claim.Token) storedActivity {
	t.Helper()
	var read storedActivity
	var at, reminder *time.Time
	if err := h.store.Pool().QueryRow(h.ctx,
		`select activity_at, activity_background, activity_kinds, activity_next_reminder_at from claims where token = $1`,
		string(token)).Scan(&at, &read.background, &read.kinds, &reminder); err != nil {
		t.Fatalf("read the activity of %s: %v", token, err)
	}
	if at != nil {
		read.at = *at
	}
	if reminder != nil {
		read.reminder = *reminder
	}
	return read
}

func TestClaimActivityIsWrittenOntoTheClaimAndReadBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", "implementer")
	registered := h.registered(bootToken, "ses_implementer")

	read := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	wake := read.Add(5 * time.Minute)
	recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Activity: claim.SessionActivity{
			At:             read,
			BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job", "subagent"}},
			Phase:          claim.PhaseActivity{NextReminderAt: &wake},
		},
	}, nil)
	if recorder.Code != http.StatusNoContent || recorder.Body.Len() != 0 {
		t.Fatalf("activity = %d with body %s, want 204 and nothing", recorder.Code, recorder.Body)
	}
	if lines := h.serverLog.lines("refused a session activity report", string(token)); len(lines) != 0 {
		t.Errorf("successful activity logged a refusal: %q", lines)
	}

	stored := readActivity(t, h, token)
	if !stored.at.Equal(read) {
		t.Errorf("activity_at = %s, want %s", stored.at, read)
	}
	if !stored.background {
		t.Error("activity_background = false, want true")
	}
	if stored.kinds != "async-job,subagent" {
		t.Errorf("activity_kinds = %q, want \"async-job,subagent\"", stored.kinds)
	}
	if !stored.reminder.Equal(wake) {
		t.Errorf("activity_next_reminder_at = %s, want %s", stored.reminder, wake)
	}

	later := read.Add(time.Minute)
	if recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Activity: claim.SessionActivity{
			At:    later,
			Phase: claim.PhaseActivity{},
		},
	}, nil); recorder.Code != http.StatusNoContent {
		t.Fatalf("the second activity = %d; body %s", recorder.Code, recorder.Body)
	}
	quiet := readActivity(t, h, token)
	if !quiet.at.Equal(later) || quiet.background || quiet.kinds != "" || !quiet.reminder.IsZero() {
		t.Errorf("the quiet report read back as %+v", quiet)
	}
}

func TestClaimActivityAfterIssueCloseNamesTheRetiredClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	if err := m.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	if got := h.stored(token); got.State != supervise.StateQueued || len(got.CapabilityHash) != 0 {
		t.Fatalf("claim after close = %+v, want queued without a capability", got)
	}
	report := claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)},
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	const ended = "the claim's session has ended; the report was not recorded"
	if got := refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED"); got != ended {
		t.Errorf("activity refusal = %q, want %q", got, ended)
	}
	if lines := h.serverLog.lines("refused a session activity report", string(token), report.SessionID, ended); len(lines) != 1 {
		t.Errorf("ended session's activity log = %q, want one line naming the claim, session and reason", lines)
	}
	wrong := report
	wrong.Secret = "wrong secret"
	wantRefusal(t, h.request(http.MethodPost, "/legion/v1/claims/activity", wrong, nil), claim.InvalidSecret.Status, claim.InvalidSecret.Message)
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	recorder = h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	if got := refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED"); got != ended {
		t.Errorf("activity refusal without a machine = %q, want %q", got, ended)
	}
	if got := readActivity(t, h, token); !got.at.IsZero() {
		t.Fatalf("the ended session recorded activity: %+v", got)
	}
}

// If this test fails because it is brittle, delete it.
func TestClaimActivityWhenRetirementIsOwedNamesTheRetiredClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	before := h.stored(token)
	if err := m.Handle(h.ctx, supervise.RequestIssueClose{Claim: token}); err != nil {
		t.Fatalf("close claim: %v", err)
	}
	if _, err := h.store.Pool().Exec(h.ctx, `update claims set state = $2, capability_hash = $3 where token = $1`,
		string(token), string(before.State), before.CapabilityHash); err != nil {
		t.Fatalf("restore the row's state before the session ended: %v", err)
	}
	if got := m.Claim(); got.State != supervise.StateQueued || len(got.CapabilityHash) != 0 {
		t.Fatalf("machine = %+v, want queued without a capability", got)
	}
	if got := h.stored(token); got.State != before.State {
		t.Fatalf("row = %s, want the earlier state %s", got.State, before.State)
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)},
	}, nil)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
}

func TestClaimActivityRefusesACallerThatCannotProveItsClaim(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", "implementer")
	registered := h.registered(bootToken, "ses_implementer")
	read := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	activity := claim.SessionActivity{At: read, Phase: claim.PhaseActivity{}}

	wrongSecret := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: "not-the-secret", Activity: activity,
	}, nil)
	if wrongSecret.Code != claim.InvalidSecret.Status {
		t.Errorf("a wrong secret = %d, want %d; body %s", wrongSecret.Code, claim.InvalidSecret.Status, wrongSecret.Body)
	}
	if lines := h.serverLog.lines("activity", string(token), "ses_implementer", "Invalid session secret"); len(lines) != 1 {
		t.Errorf("wrong-secret activity log = %q, want one line naming the claim, session and reason", lines)
	}

	unknown := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: "legion-legion-legion-999-implementer", SessionID: "ses_other",
		Secret: registered.Secret, Activity: activity,
	}, nil)
	if unknown.Code != claim.InvalidSecret.Status {
		t.Errorf("a claim the daemon does not hold = %d, want %d; body %s", unknown.Code, claim.InvalidSecret.Status, unknown.Body)
	}
	if lines := h.serverLog.lines("activity", "legion-legion-legion-999-implementer", "ses_other", "Invalid session secret"); len(lines) != 1 {
		t.Errorf("unknown-claim activity log = %q, want one line naming the claim, session and reason", lines)
	}

	nameless := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		SessionID: "ses_implementer", Secret: registered.Secret, Activity: activity,
	}, nil)
	if nameless.Code != http.StatusBadRequest {
		t.Errorf("a body naming no claim = %d, want 400; body %s", nameless.Code, nameless.Body)
	}

	undated := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
	}, nil)
	if undated.Code != http.StatusBadRequest {
		t.Errorf("a report with no reading time = %d, want 400; body %s", undated.Code, undated.Body)
	}
	if lines := h.serverLog.lines("activity", string(token), "activity.at is required"); len(lines) != 1 {
		t.Errorf("undated activity log = %q, want one line naming the claim and reason", lines)
	}
	if lines := h.serverLog.lines("activity", "not-the-secret"); len(lines) != 0 {
		t.Errorf("activity logs disclose the supplied secret: %q", lines)
	}

	if stored := readActivity(t, h, token); !stored.at.IsZero() {
		t.Errorf("a refused report left activity_at at %s", stored.at)
	}
}

func TestClaimActivityRefusalNamesTheSendingSession(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	const issue = "LEGION-208"
	roleToken, roleBoot := h.launch(issue, claim.RoleImplementer)
	h.registered(roleBoot, "ses_role_implementer")
	agentToken, err := claim.AgentToken(testProject, issue, "implementer-2")
	if err != nil {
		t.Fatalf("agent token: %v", err)
	}
	_, agentBoot := h.launchAs(issue, issue, claim.RoleImplementer, agentToken)
	agent := h.registered(agentBoot, "ses_agent_two")
	if agent.ClaimToken != agentToken {
		t.Fatalf("registered claim = %s, want %s", agent.ClaimToken, agentToken)
	}

	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	report := claim.ActivityRequest{
		ClaimToken: roleToken, SessionID: "ses_agent_two", Secret: agent.Secret,
		Activity: claim.SessionActivity{At: at},
	}
	refused := h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	if refused.Code != claim.InvalidSecret.Status {
		t.Fatalf("old plugin's report = %d, want %d; body %s", refused.Code, claim.InvalidSecret.Status, refused.Body)
	}
	if lines := h.serverLog.lines("refused a session activity report", string(roleToken), "ses_agent_two", "Invalid session secret"); len(lines) != 1 {
		t.Errorf("refusal log = %q, want one line naming the token, sending session and reason", lines)
	}
	if stored := readActivity(t, h, agentToken); !stored.at.IsZero() {
		t.Errorf("refused report recorded activity at %s", stored.at)
	}

	report.ClaimToken = agentToken
	report.Activity.At = at.Add(time.Second)
	accepted := h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	if accepted.Code != http.StatusNoContent {
		t.Fatalf("registered claim's report = %d, want 204; body %s", accepted.Code, accepted.Body)
	}
	if stored := readActivity(t, h, agentToken); !stored.at.Equal(report.Activity.At) {
		t.Errorf("recorded activity at %s, want %s", stored.at, report.Activity.At)
	}
	if lines := h.serverLog.lines(agent.Secret); len(lines) != 0 {
		t.Errorf("activity logs disclose the supplied secret: %q", lines)
	}
}

type latchedClaimActivity struct {
	ClaimActivityStore
	entered chan struct{}
	proceed chan struct{}
	once    sync.Once
}

func (l *latchedClaimActivity) PutRegisteredClaimActivity(ctx context.Context, token claim.Token, generation uint64, session string, capability []byte, activity claim.SessionActivity) (bool, error) {
	l.once.Do(func() { close(l.entered) })
	select {
	case <-l.proceed:
		return l.ClaimActivityStore.PutRegisteredClaimActivity(ctx, token, generation, session, capability, activity)
	case <-ctx.Done():
		return false, ctx.Err()
	}
}

func TestAuthenticatedBackgroundActivityOrdersAgainstReleaseAdmission(t *testing.T) {
	t.Parallel()
	for _, writerWins := range []bool{true, false} {
		name := "reservation wins"
		if writerWins {
			name = "background report wins"
		}
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			token, boot := h.launch("LEGION-208", claim.RoleImplementer)
			session := "ses_release_activity"
			registered := h.registered(boot, session)
			machine, found := h.supervisor.Machine(token)
			if !found {
				t.Fatal("registered claim has no machine")
			}
			storage := &latchedClaimActivity{ClaimActivityStore: h.store, entered: make(chan struct{}), proceed: make(chan struct{})}
			proceed := sync.OnceFunc(func() { close(storage.proceed) })
			t.Cleanup(proceed)
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
				Pool: h.store.Pool(), ClaimActivity: storage, Log: slog.New(slog.NewTextHandler(h.serverLog, nil))})
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			t.Cleanup(cancel)
			body := claim.ActivityRequest{ClaimToken: token, SessionID: session, Secret: registered.Secret,
				Activity: claim.SessionActivity{At: time.Now().UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}}}
			post := func(ctx context.Context, body claim.ActivityRequest) int {
				raw, err := json.Marshal(body)
				if err != nil {
					t.Error(err)
					return 0
				}
				response := httptest.NewRecorder()
				h.handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(raw)))
				return response.Code
			}
			quiet := machine.View()
			admit := func() (func(), bool) {
				_, release, ok := supervise.AdmitProjectRelease(ctx, []*supervise.Machine{machine}, func(current []supervise.ClaimView) bool {
					return quiet.SameSettledActivity(current[0])
				})
				return release, ok
			}
			if writerWins {
				done := make(chan int, 1)
				go func() { done <- post(ctx, body) }()
				select {
				case <-storage.entered:
				case status := <-done:
					t.Fatalf("authenticated report returned %d before entering storage", status)
				case <-ctx.Done():
					t.Fatal("authenticated report did not enter storage")
				}
				if release, admitted := admit(); admitted {
					release()
					t.Fatal("quiet claim admitted a release while its authenticated background report was in flight")
				}
				proceed()
				select {
				case status := <-done:
					if status != http.StatusNoContent {
						t.Fatalf("activity write returned %d", status)
					}
				case <-ctx.Done():
					t.Fatal("the authenticated report did not complete")
				}
				if release, admitted := admit(); admitted {
					release()
					t.Fatal("the earlier quiet observation still admitted release after the activity write completed")
				}
				if stored := readActivity(t, h, token); !stored.background || machine.View().State != quiet.State {
					t.Fatalf("activity did not change independently of foreground state: stored %+v, state %s", stored, machine.View().State)
				}
				return
			}

			release, admitted := admit()
			if !admitted {
				t.Fatal("the registered quiet claim did not admit release")
			}
			defer release()
			waiting, stopWaiting := context.WithTimeout(ctx, 100*time.Millisecond)
			post(waiting, body)
			stopWaiting()
			select {
			case <-storage.entered:
				t.Fatal("an authenticated background report entered storage during release admission")
			default:
			}
			proceed()
			release()
			if status := post(ctx, body); status != http.StatusNoContent {
				t.Fatalf("background report after release admission = %d", status)
			}
			body.Activity = claim.SessionActivity{At: time.Now().UTC()}
			if status := post(ctx, body); status != http.StatusNoContent {
				t.Fatalf("terminal activity report after release admission = %d", status)
			}
			if stored := readActivity(t, h, token); stored.background || stored.at.IsZero() {
				t.Fatalf("terminal activity report was lost: %+v", stored)
			}
		})
	}
}

func TestAuthenticatedActivityCannotWriteAfterDurableReleaseRetirement(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	session := "ses_release_retired_activity"
	registered := h.registered(boot, session)
	machine, found := h.supervisor.Machine(token)
	if !found {
		t.Fatal("the registered claim has no machine")
	}
	initial := machine.View().Claim
	storage := &latchedClaimActivity{ClaimActivityStore: h.store, entered: make(chan struct{}), proceed: make(chan struct{})}
	unblock := sync.OnceFunc(func() { close(storage.proceed) })
	t.Cleanup(unblock)
	h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		Pool: h.store.Pool(), ClaimActivity: storage, Log: slog.New(slog.NewTextHandler(h.serverLog, nil))})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	t.Cleanup(cancel)
	body, err := json.Marshal(claim.ActivityRequest{ClaimToken: token, SessionID: session, Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Now().UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}}}})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan int, 1)
	go func() {
		response := httptest.NewRecorder()
		h.handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(body)))
		done <- response.Code
	}()
	select {
	case <-storage.entered:
	case status := <-done:
		t.Fatalf("the live authenticated request returned %d before reaching the storage latch", status)
	case <-ctx.Done():
		t.Fatal("the live authenticated request did not reach the storage latch")
	}
	target := supervise.ProjectReleaseTarget{Claim: token, Issue: initial.Issue, Tree: initial.Tree,
		Generation: initial.Generation, Session: initial.Session, Locator: initial.Locator}
	admitted, release, ok := supervise.AdmitProjectRelease(ctx, []*supervise.Machine{machine}, func(views []supervise.ClaimView) bool {
		return target.Matches(views[0].Claim)
	})
	if !ok {
		t.Fatal("the forced release could not reserve its exact worker")
	}
	defer release()
	if err := machine.Handle(admitted, supervise.RequestEnd{Claim: token, ProjectRelease: true,
		CutsTurn: true, Reason: "the project release's bound passed", ProjectTarget: &target}); err != nil {
		t.Fatal(err)
	}
	stored := h.stored(token)
	if stored.State != supervise.StateQueued || stored.Generation != initial.Generation || len(stored.CapabilityHash) != 0 {
		t.Fatalf("the end did not durably retire the same generation: state %s, generation %d, capability bytes %d",
			stored.State, stored.Generation, len(stored.CapabilityHash))
	}
	before := readActivity(t, h, token)
	unblock()
	select {
	case status := <-done:
		if status == http.StatusNoContent {
			t.Fatal("a report authenticated before the durable end was accepted after its capability retired")
		}
	case <-ctx.Done():
		t.Fatal("the previously authenticated report did not finish")
	}
	if after := readActivity(t, h, token); after != before {
		t.Fatalf("the report changed the retired worker's activity: before %+v, after %+v", before, after)
	}
}
