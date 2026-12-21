package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// storedActivity is the four activity columns of a claim's row, which is where the report lives
// and what the idle rule reads: a route that wrote onto the claim's machine and nothing else
// would pass against the machine and fail here. No claim read carries them.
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

// INFRA-945: the four values the idle rule reads of a live session reach the claim's row and come
// back from it. The route decides nothing about the claim, so nothing but those four moves.
func TestClaimActivityIsWrittenOntoTheClaimAndReadBack(t *testing.T) {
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

	// The work ended and no reminder is armed any more: an empty kind list and no wake are
	// written as such, never left at what the last report said.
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

func TestActivityOfARegisteredNamedClaimEndsWithItsProcess(t *testing.T) {
	h := newHarness(t)
	named, err := claim.AgentToken(testProject, "LEGION-208", "implementer-2")
	if err != nil {
		t.Fatal(err)
	}
	token, boot := h.launchAs("LEGION-208", "LEGION-208", claim.RoleImplementer, named)
	const session = "ses_implementer_2"
	registered := h.registered(boot, session)
	if registered.ClaimToken != named {
		t.Fatalf("registered claim = %s, want %s", registered.ClaimToken, named)
	}
	generation := h.stored(token).Generation
	if rec := h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: session, Secret: registered.Secret, Generation: generation,
	}, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("ready = %d: %s", rec.Code, rec.Body)
	}
	report := claim.ActivityRequest{ClaimToken: registered.ClaimToken, SessionID: session, Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC),
			BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}}}
	if rec := h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("activity = %d: %s", rec.Code, rec.Body)
	}
	if got := readActivity(t, h, named); !got.background {
		t.Fatalf("named claim's live report = %+v, want running work", got)
	}
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("named claim has no machine")
	}
	if err := m.Handle(h.ctx, supervise.RequestSuspend{Claim: token, By: supervise.SuspendedByOperator, Reason: "end the process"}); err != nil {
		t.Fatal(err)
	}
	if c := h.stored(token); c.State != supervise.StateSuspended || c.Generation != generation {
		t.Fatalf("claim after suspend = %s at launch %d, want suspended at launch %d", c.State, c.Generation, generation)
	}
	if got := readActivity(t, h, named); got != (storedActivity{}) {
		t.Fatalf("named claim still has activity after the process ended: %+v", got)
	}
}

// A turn can end after its retro's completion has closed the issue's claim.
func TestClaimActivityAfterIssueCloseNamesTheRetiredClaim(t *testing.T) {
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
	if got := h.stored(token); got.State != supervise.StateRetired || len(got.CapabilityHash) != 0 {
		t.Fatalf("claim after close = %+v, want retired without a capability", got)
	}
	report := claim.ActivityRequest{
		ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)},
	}
	recorder := h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	if lines := h.serverLog.lines("activity", string(token), "retired"); len(lines) != 1 {
		t.Errorf("retired activity log = %q, want one line naming the claim and retirement", lines)
	}
	wrong := report
	wrong.Secret = "wrong secret"
	refused(t, h.request(http.MethodPost, "/legion/v1/claims/activity", wrong, nil), http.StatusConflict, "CLAIM_RETIRED")
	// A stored retired claim answers identically when the daemon no longer holds its machine.
	h.supervisor.mu.Lock()
	delete(h.supervisor.machines, token)
	h.supervisor.mu.Unlock()
	recorder = h.request(http.MethodPost, "/legion/v1/claims/activity", report, nil)
	refused(t, recorder, http.StatusConflict, "CLAIM_RETIRED")
	if got := readActivity(t, h, token); !got.at.IsZero() {
		t.Fatalf("retired claim recorded activity: %+v", got)
	}
}

// A failed retirement write can leave the machine retired while the row still holds its live
// state (TestAStopWhoseRetireWriteFailsLeavesTheClaimAsStored). Recreate those two readings.
func TestClaimActivityWhenRetirementIsOwedNamesTheRetiredClaim(t *testing.T) {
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
		t.Fatalf("restore the row's pre-retirement state: %v", err)
	}
	if got := m.Claim(); got.State != supervise.StateRetired || len(got.CapabilityHash) != 0 {
		t.Fatalf("machine = %+v, want retired without a capability", got)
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

// A report nobody can prove they own tells the daemon nothing: a wrong secret, a claim the daemon
// does not hold, and a body naming no claim are all refused, and the claim keeps what it had.
func TestClaimActivityRefusesACallerThatCannotProveItsClaim(t *testing.T) {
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
