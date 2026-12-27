package api

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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

func TestFinalWorkspaceSaveIsReportedToTheDaemon(t *testing.T) {
	t.Parallel()
	h, _ := sessionHoldHarness(t)
	token, bootToken := h.podRole("LEGION-208", claim.RoleImplementer, 1)
	const session = "ses_implementer"
	registered := h.registered(bootToken, session)
	report := map[string]any{
		"claimToken": token,
		"sessionId":  session,
		"secret":     registered.Secret,
		"activity":   claim.SessionActivity{At: time.Now().UTC().Add(-time.Hour)},
		"finalSave":  map[string]string{"state": "superseded", "detail": "a newer pod holds the workspace"},
	}
	const route = "/legion/v1/claims/activity"
	report["secret"] = "wrong secret"
	if got := h.request(http.MethodPost, route, report, nil); got.Code == http.StatusNoContent {
		t.Fatal("the daemon accepted a final save report from an unauthenticated caller")
	}
	if lines := h.serverLog.lines("final workspace save", string(token)); len(lines) != 0 {
		t.Fatalf("the daemon logged an unauthenticated final save report: %q", lines)
	}
	report["secret"] = registered.Secret
	ordinary := claim.ActivityRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret,
		Activity: claim.SessionActivity{At: time.Now().UTC()},
	}
	if got := h.request(http.MethodPost, route, ordinary, nil); got.Code != http.StatusNoContent {
		t.Fatalf("ordinary activity before final save = %d: %s", got.Code, got.Body)
	}
	t.Run("rejects recorded", func(t *testing.T) {
		unsupported := ordinary
		unsupported.FinalSave = &claim.FinalSave{State: "recorded", Detail: "the daemon has the receipt"}
		if got := h.request(http.MethodPost, route, unsupported, nil); got.Code != http.StatusBadRequest {
			t.Fatalf("final save report with state recorded = %d, want 400: %s", got.Code, got.Body)
		}
		var kept bool
		if err := h.store.Pool().QueryRow(h.ctx,
			`select final_workspace_save is not null from claims where token = $1`, string(token)).Scan(&kept); err != nil {
			t.Fatalf("read the claim's final save: %v", err)
		}
		if kept {
			t.Fatal("the refused recorded report left a final save receipt on the claim")
		}
	})
	before := time.Now().UTC()
	if got := h.request(http.MethodPost, route, report, nil); got.Code != http.StatusNoContent {
		t.Fatalf("final workspace save report = %d, want 204: %s", got.Code, got.Body)
	}
	after := time.Now().UTC()
	if lines := h.serverLog.lines("final workspace save", string(token), session, "superseded", "a newer pod holds the workspace"); len(lines) != 1 {
		t.Fatalf("daemon logged %q, want the authenticated final save result", lines)
	}
	delete(report, "finalSave")
	if got := h.request(http.MethodPost, route, report, nil); got.Code != http.StatusNoContent {
		t.Fatalf("ordinary activity after final save = %d: %s", got.Code, got.Body)
	}
	var state, detail, pod string
	var generation int64
	var receivedAt time.Time
	err := h.store.Pool().QueryRow(h.ctx, `
		select final_workspace_save->>'state', final_workspace_save->>'detail',
			(final_workspace_save->>'generation')::bigint, final_workspace_save->>'pod_uid',
			(final_workspace_save->>'received_at')::timestamptz
		from claims where token = $1
	`, string(token)).Scan(&state, &detail, &generation, &pod, &receivedAt)
	if err != nil {
		t.Fatalf("the final save was not written onto the claim: %v", err)
	}
	machine, ok := h.supervisor.Machine(token)
	if !ok || state != "superseded" || detail != "a newer pod holds the workspace" ||
		uint64(generation) != machine.Claim().Generation || pod != "pod-legion-208" {
		t.Fatalf("final save read from the claim = %q %q generation %d pod %q", state, detail, generation, pod)
	}
	if receivedAt.Before(before.Truncate(time.Microsecond)) || receivedAt.After(after) {
		t.Fatalf("final save receipt time = %s, want it between request and response (%s to %s)", receivedAt, before, after)
	}

	next := machine.Claim()
	next.Generation++
	next.State = supervise.StateLaunching
	if over, err := h.store.PutClaim(h.ctx, next); err != nil || over {
		t.Fatalf("replace the claim's generation: over = %t, error = %v", over, err)
	}
	hasReplacementReceipt := func(t *testing.T) bool {
		t.Helper()
		var present bool
		if err := h.store.Pool().QueryRow(h.ctx, `
			select final_workspace_save is not null from claims where token = $1 and generation = $2
		`, string(token), int64(next.Generation)).Scan(&present); err != nil {
			t.Fatalf("read the replacement generation: %v", err)
		}
		return present
	}
	if hasReplacementReceipt(t) {
		t.Fatal("the replacement generation inherited the old final save receipt")
	}

	t.Run("rejects stale receipt", func(t *testing.T) {
		late := time.Now().UTC()
		known, err := h.store.PutClaimActivityWithFinalSave(h.ctx, token, claim.SessionActivity{At: late}, claim.FinalSaveReceipt{
			FinalSave:  claim.FinalSave{State: "stored", Detail: "the old pod saved after its claim was replaced"},
			Generation: uint64(generation), PodUID: pod, ReceivedAt: late,
		})
		if err != nil || known {
			t.Fatalf("write a final save from the old generation: known = %v, error = %v", known, err)
		}
		if hasReplacementReceipt(t) {
			t.Fatal("the late final save wrote a receipt onto the replacement generation")
		}
	})
}

func TestFinalWorkspaceSaveCanReportWhileItsClaimStops(t *testing.T) {
	t.Parallel()
	h, _ := sessionHoldHarness(t)
	token, boot := h.podRole("LEGION-208", claim.RoleImplementer, 1)
	const session = "ses_implementer"
	registered := h.registered(boot, session)
	h.readyAt(token, session, registered)
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatal("claim has no machine")
	}
	stopping, finish := make(chan struct{}), make(chan struct{})
	h.runtime.HoldStop(func(runtime.Locator) {
		close(stopping)
		<-finish
	})
	stopped := make(chan error, 1)
	var reported chan struct{}
	go func() {
		stopped <- m.Handle(h.ctx, supervise.RequestEnd{Claim: token, ProjectRelease: true, CutsTurn: true})
	}()
	t.Cleanup(func() {
		close(finish)
		if err := <-stopped; err != nil {
			t.Errorf("stop the claim: %v", err)
		}
		if reported != nil {
			<-reported
		}
	})
	select {
	case <-stopping:
	case <-time.After(2 * time.Second):
		t.Fatal("ending the claim did not reach its runtime")
	}
	reply := make(chan int, 1)
	reported = make(chan struct{})
	go func() {
		defer close(reported)
		reply <- h.requestUnsettled(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
			ClaimToken: token, SessionID: session, Secret: registered.Secret,
			Activity:  claim.SessionActivity{At: time.Now().UTC()},
			FinalSave: &claim.FinalSave{State: "local", Detail: "the snapshot is still on the pod"},
		}, nil).Code
	}()
	select {
	case got := <-reply:
		if got != http.StatusNoContent {
			t.Fatalf("final save during stop = %d, want 204", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the final save report waited for its own claim to stop")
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
