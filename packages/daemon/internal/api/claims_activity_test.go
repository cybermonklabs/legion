package api

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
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

func TestARefusalOnlyActivityReportStoresNoActivity(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	before := h.stored(token)

	result := h.request(http.MethodPost, "/legion/v1/claims/activity", map[string]any{
		"claimToken": token, "sessionId": "ses_implementer", "secret": registered.Secret,
		"generation": registered.Generation, "capacityRefusalCount": 1,
		"capacityRefusals": []map[string]int{{"ordinal": 1, "status": 529, "ageMs": 10}},
	}, nil)
	if result.Code != http.StatusNoContent {
		t.Fatalf("refusal-only activity = %d, want 204; body %s", result.Code, result.Body)
	}
	if got := readActivity(t, h, token); got != (storedActivity{}) {
		t.Fatalf("a refusal-only report wrote activity: %+v", got)
	}
	after := h.stored(token)
	if len(after.TurnOutcomes) != len(before.TurnOutcomes) || after.ProviderErrorRun != before.ProviderErrorRun ||
		!after.LastTurnEnd.Equal(before.LastTurnEnd) || after.State != before.State {
		t.Fatalf("a refusal-only report changed the claim's turn or state: state %s, end %v, outcomes %v, run %d",
			after.State, after.LastTurnEnd, after.TurnOutcomes, after.ProviderErrorRun)
	}
}

type capacityObservation struct {
	claim  string
	status int
	at     time.Time
}

func TestEachNewCapacityRefusalOfAClaimReachesTheHoldOnce(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registered := h.registered(boot, "ses_implementer")
	now := time.Unix(120, 0).UTC()
	var got []capacityObservation
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens,
		CapacityRefusalNow: func() time.Time { return now },
		OnCapacityRefusal: func(token string, status int, at, received time.Time) {
			if !received.Equal(now) {
				t.Errorf("refusal received at %s, want %s", received, now)
			}
			got = append(got, capacityObservation{token, status, at})
		},
	})
	send := func(count int, refusals ...map[string]int) {
		t.Helper()
		report := h.requestUnsettled(http.MethodPost, "/legion/v1/claims/activity", map[string]any{
			"claimToken": token, "sessionId": "ses_implementer", "secret": registered.Secret,
			"generation": registered.Generation, "capacityRefusalCount": count, "capacityRefusals": refusals,
		}, nil)
		if report.Code != http.StatusNoContent {
			t.Fatalf("activity = %d, want 204; body %s", report.Code, report.Body)
		}
	}
	newest := map[string]int{"ordinal": 4, "status": 529, "ageMs": 2_000}
	earlier := map[string]int{"ordinal": 2, "status": 429, "ageMs": 30_000}
	tooOld := map[string]int{"ordinal": 1, "status": 429, "ageMs": 60_001}
	send(4, newest, newest, earlier, tooOld)
	now = time.Unix(121, 0).UTC()
	send(4, newest, earlier)
	want := []capacityObservation{
		{string(token), 429, time.Unix(90, 0).UTC()},
		{string(token), 529, time.Unix(118, 0).UTC()},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("accepted reports = %+v, want %+v", got, want)
	}

	machine := h.supervisor.restart(t, token)
	got = nil
	send(4, map[string]int{"ordinal": 4, "status": 529, "ageMs": 61_000}, tooOld)
	if len(got) != 0 {
		t.Fatalf("accepted old reports after restart: %+v", got)
	}
	if count := machine.CapacityRefusalCount(); count != 4 {
		t.Fatalf("retained count after the old refusals = %d, want 4", count)
	}
	send(4, newest, earlier)
	if len(got) != 0 {
		t.Fatalf("accepted the same refusal ordinals after restart: %+v", got)
	}
	send(5, newest, map[string]int{"ordinal": 5, "status": 429, "ageMs": 500})
	want = []capacityObservation{{string(token), 429, time.UnixMilli(120_500).UTC()}}
	if !slices.Equal(got, want) {
		t.Fatalf("accepted reports after restart = %+v, want the new refusal %+v", got, want)
	}
}

type delayedClaimActivity struct {
	ClaimActivityStore
	afterWrite func()
}

func (s delayedClaimActivity) PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
	stored, err := s.ClaimActivityStore.PutClaimActivity(ctx, token, generation, activity)
	s.afterWrite()
	return stored, err
}

func TestAcceptedCapacityReportKeepsItsReceiptTime(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	first, firstBoot := h.launch("LEGION-208", claim.RoleImplementer)
	firstSession := h.registered(firstBoot, "ses_first_capacity")
	second, secondBoot := h.launch("LEGION-209", claim.RoleImplementer)
	secondSession := h.registered(secondBoot, "ses_second_capacity")
	origin := time.Unix(1000, 0).UTC()
	now := origin
	pacer := wakepace.NewPacer(wakepace.New(8, 1, nil), func() time.Time { return now }, func(time.Time, func()) {})
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens,
		ClaimActivity:      delayedClaimActivity{h.store, func() { now = now.Add(2 * time.Second) }},
		CapacityRefusalNow: func() time.Time { return now },
		OnCapacityRefusal:  pacer.ReportReceivedCapacityRefusal,
	})
	post := func(token claim.Token, session, secret string, generation uint64, ordinal, age int, withActivity bool) {
		t.Helper()
		body := map[string]any{
			"claimToken": token, "sessionId": session, "secret": secret, "generation": generation,
			"capacityRefusalCount": ordinal,
			"capacityRefusals":     []map[string]int{{"ordinal": ordinal, "status": 429, "ageMs": age}},
		}
		if withActivity {
			body["activity"] = claim.SessionActivity{At: origin}
		}
		result := h.requestUnsettled(http.MethodPost, "/legion/v1/claims/activity", body, nil)
		if result.Code != http.StatusNoContent {
			t.Fatalf("capacity report %d for %s = %d, want 204; body %s", ordinal, token, result.Code, result.Body)
		}
	}
	post(first, "ses_first_capacity", firstSession.Secret, firstSession.Generation, 1, 0, false)
	now = origin.Add(10 * time.Second)
	post(second, "ses_second_capacity", secondSession.Secret, secondSession.Generation, 1, 0, false)
	if hold := pacer.CapacityHold(); hold != nil {
		t.Fatalf("two reports began a hold: %+v", hold)
	}
	now = origin.Add(59 * time.Second)
	post(first, "ses_first_capacity", firstSession.Secret, firstSession.Generation, 2, 59000, true)
	machine, found := h.supervisor.Machine(first)
	if !found || machine.CapacityRefusalCount() != 2 || !now.Equal(origin.Add(61*time.Second)) {
		t.Fatalf("fixture did not delay and accept the 59-second refusal at the supervisor, clock %s", now)
	}
	hold := pacer.CapacityHold()
	if hold == nil || !hold.Until.Equal(origin.Add(130*time.Second)) || len(hold.Cause) != 3 {
		t.Fatalf("three reports from two claims were accepted but no matching capacity hold began: %+v", hold)
	}
}

func TestTheActivityRouteTakesTheRefusalCount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	token, oldBoot := h.launch("LEGION-208", claim.RoleImplementer)
	old := h.registered(oldBoot, "ses_implementer")
	boot := h.relaunch(token)
	current := h.registered(boot, "ses_implementer")
	if boot == oldBoot || current.Generation <= old.Generation {
		t.Fatalf("fixture did not replace the launch: old %d, current %d", old.Generation, current.Generation)
	}
	var got []capacityObservation
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens,
		OnCapacityRefusal: func(token string, status int, at, _ time.Time) {
			got = append(got, capacityObservation{token, status, at})
		},
	})
	for _, tc := range []struct {
		name string
		auth map[string]any
		code int
	}{
		{"old boot", map[string]any{"bootToken": oldBoot, "generation": old.Generation}, http.StatusForbidden},
		{"wrong boot generation", map[string]any{"bootToken": boot, "generation": old.Generation}, http.StatusConflict},
		{"wrong secret", map[string]any{"claimToken": token, "sessionId": "ses_implementer", "secret": old.Secret, "generation": current.Generation}, http.StatusForbidden},
		{"wrong session", map[string]any{"claimToken": token, "sessionId": "wrong_session", "secret": current.Secret, "generation": current.Generation}, http.StatusForbidden},
		{"wrong session generation", map[string]any{"claimToken": token, "sessionId": "ses_implementer", "secret": current.Secret, "generation": old.Generation}, http.StatusConflict},
		{"two authorities", map[string]any{"bootToken": boot, "claimToken": token, "generation": current.Generation}, http.StatusBadRequest},
		{"current boot", map[string]any{"bootToken": boot, "generation": current.Generation}, http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.auth["capacityRefusalCount"] = 1
			tc.auth["capacityRefusals"] = []map[string]int{{"ordinal": 1, "status": 429, "ageMs": 0}}
			report := h.requestUnsettled(http.MethodPost, "/legion/v1/claims/activity", tc.auth, nil)
			if report.Code != tc.code {
				t.Fatalf("activity = %d, want %d; body %s", report.Code, tc.code, report.Body)
			}
			if tc.code != http.StatusNoContent && len(got) != 0 {
				t.Fatalf("refused authority reached the hold: %+v", got)
			}
		})
	}
	if len(got) != 1 || got[0].claim != string(token) || got[0].status != 429 {
		t.Fatalf("accepted reports = %+v, want one 429 for %s", got, token)
	}
}
