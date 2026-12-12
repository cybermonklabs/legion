package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
// back from it. The route decides nothing about the claim, so nothing but those four moves; the
// hook it hands a stored report to (Options.ActivityStored) has a test of its own below.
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

	unknown := h.request(http.MethodPost, "/legion/v1/claims/activity", claim.ActivityRequest{
		ClaimToken: "legion-legion-legion-999-implementer", SessionID: "ses_other",
		Secret: registered.Secret, Activity: activity,
	}, nil)
	if unknown.Code != claim.InvalidSecret.Status {
		t.Errorf("a claim the daemon does not hold = %d, want %d; body %s", unknown.Code, claim.InvalidSecret.Status, unknown.Body)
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

	if stored := readActivity(t, h, token); !stored.at.IsZero() {
		t.Errorf("a refused report left activity_at at %s", stored.at)
	}
}

// activityWrites is the store's activity write with a step of the test's own before it: a write
// the database fails, or the claim's next launch committed between the route's check of the
// secret and its write, as a relaunch commits it (store.Store.PutClaimActivity's doc).
type activityWrites struct {
	ClaimActivityStore
	before func(ctx context.Context, token claim.Token) error
}

func (w *activityWrites) PutClaimActivity(ctx context.Context, token claim.Token, generation uint64, activity claim.SessionActivity) (bool, error) {
	if w.before != nil {
		if err := w.before(ctx, token); err != nil {
			return false, err
		}
	}
	return w.ClaimActivityStore.PutClaimActivity(ctx, token, generation, activity)
}

// answerWatch says whether the route has answered: the hook must run before it does.
type answerWatch struct {
	http.ResponseWriter
	answered bool
}

func (w *answerWatch) WriteHeader(status int) {
	w.answered = true
	w.ResponseWriter.WriteHeader(status)
}

// A report the store took is handed to Options.ActivityStored once the write has landed and
// before the route answers, with the launch it was written onto and the daemon's clock read before
// the write; the hook reads the store, as the daemon's does, and finds the report there. A report
// older than the one recorded is still a write the store took at that launch, so the hook is told
// of it too, and the store answers the newer report it kept: the daemon's hook decides on what the
// store holds, never on the request's body. A caller that hangs up once the store took its report
// still has the hook read it, since a lost read would leave the holds it ended to a later
// decision. A report the route refuses, one whose launch the claim left before the write, and one
// the store could not write tell the hook nothing.
func TestTheActivityRouteHandsAStoredReportToTheHook(t *testing.T) {
	h := newHarness(t)
	token, bootToken := h.launch("LEGION-208", "implementer")
	registered := h.registered(bootToken, "ses_implementer")
	m, ok := h.supervisor.Machine(token)
	if !ok {
		t.Fatalf("no machine for %s", token)
	}
	launch := m.Claim().Generation
	received := time.Date(2026, 11, 1, 12, 30, 0, 0, time.UTC)

	type told struct {
		token      claim.Token
		generation uint64
		received   time.Time
		stored     supervise.ActivityReport
		held       bool
		answered   bool
	}
	var (
		hook   []told
		watch  *answerWatch
		writes = &activityWrites{ClaimActivityStore: h.store}
		// cancelRequest ends the context of the request post is serving. hangUpAfterWrite has the
		// hook call it once the store has taken the report and before the hook reads it, as a
		// caller that hangs up at that moment ends its request.
		cancelRequest    context.CancelFunc
		hangUpAfterWrite bool
	)
	handler := NewServer("127.0.0.1", 8437, Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		Log:  slog.New(slog.NewTextHandler(io.Discard, nil)),
		Pool: h.store.Pool(), ClaimActivity: writes,
		Now: func() time.Time { return received },
		ActivityStored: func(ctx context.Context, token claim.Token, generation uint64, receivedAt time.Time) {
			if hangUpAfterWrite {
				cancelRequest()
			}
			stored, held, err := h.store.ClaimActivity(ctx, token, generation)
			if err != nil {
				t.Errorf("the hook's read of the stored report: %v", err)
			}
			hook = append(hook, told{token: token, generation: generation, received: receivedAt, stored: stored, held: held, answered: watch.answered})
		},
	}).Handler
	post := func(req claim.ActivityRequest) int {
		t.Helper()
		body, err := json.Marshal(req)
		if err != nil {
			t.Fatalf("encode the activity: %v", err)
		}
		recorder := httptest.NewRecorder()
		watch = &answerWatch{ResponseWriter: recorder}
		request := httptest.NewRequest(http.MethodPost, "/legion/v1/claims/activity", bytes.NewReader(body))
		ctx, cancel := context.WithCancel(request.Context())
		defer cancel()
		cancelRequest = cancel
		handler.ServeHTTP(watch, request.WithContext(ctx))
		return recorder.Code
	}
	report := func(at time.Time, running bool) claim.ActivityRequest {
		activity := claim.SessionActivity{At: at, Phase: claim.PhaseActivity{}}
		if running {
			activity.BackgroundWork = claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}
		}
		return claim.ActivityRequest{ClaimToken: token, SessionID: "ses_implementer", Secret: registered.Secret, Activity: activity}
	}
	wantTold := func(row string, at time.Time, running bool) {
		t.Helper()
		if len(hook) != 1 {
			t.Fatalf("%s: the hook was told %d times, want once: %+v", row, len(hook), hook)
		}
		got := hook[0]
		hook = nil
		if got.token != token || got.generation != launch || !got.received.Equal(received) {
			t.Fatalf("%s: the hook was told %s at launch %d received %s, want %s at %d received %s",
				row, got.token, got.generation, got.received, token, launch, received)
		}
		if got.answered {
			t.Fatalf("%s: the route answered before it told the hook", row)
		}
		if !got.held || !got.stored.At.Equal(at) || got.stored.Background != running {
			t.Fatalf("%s: the hook read %+v (held %t) from the store, want the report read at %s with running %t",
				row, got.stored, got.held, at, running)
		}
	}

	running := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	if code := post(report(running, true)); code != http.StatusNoContent {
		t.Fatalf("a running report = %d, want 204", code)
	}
	wantTold("a running report", running, true)

	quiet := running.Add(time.Minute)
	if code := post(report(quiet, false)); code != http.StatusNoContent {
		t.Fatalf("a report that nothing runs = %d, want 204", code)
	}
	wantTold("a report that nothing runs", quiet, false)

	// An earlier reading that lands late: the store keeps the later one and still answers known.
	if code := post(report(running.Add(-time.Minute), true)); code != http.StatusNoContent {
		t.Fatalf("a report older than the stored one = %d, want 204", code)
	}
	wantTold("a report older than the stored one", quiet, false)

	// The caller hangs up once the store has taken its report: the hook still reads it.
	hungUp := quiet.Add(30 * time.Second)
	hangUpAfterWrite = true
	if code := post(report(hungUp, false)); code != http.StatusNoContent {
		t.Fatalf("a report whose caller hung up after the write = %d, want 204", code)
	}
	hangUpAfterWrite = false
	wantTold("a report whose caller hung up after the write", hungUp, false)

	refused := report(quiet.Add(time.Minute), false)
	refused.Secret = "not-the-secret"
	if code := post(refused); code != claim.InvalidSecret.Status {
		t.Errorf("a wrong secret = %d, want %d", code, claim.InvalidSecret.Status)
	}
	unknown := report(quiet.Add(time.Minute), false)
	unknown.ClaimToken = "legion-legion-legion-999-implementer"
	if code := post(unknown); code != claim.InvalidSecret.Status {
		t.Errorf("a claim the daemon does not hold = %d, want %d", code, claim.InvalidSecret.Status)
	}
	undated := report(time.Time{}, false)
	if code := post(undated); code != http.StatusBadRequest {
		t.Errorf("a report with no reading time = %d, want 400", code)
	}
	if len(hook) != 0 {
		t.Fatalf("refused reports told the hook %+v", hook)
	}

	writes.before = func(context.Context, claim.Token) error { return errors.New("the database closed the connection") }
	if code := post(report(quiet.Add(time.Minute), false)); code != http.StatusInternalServerError {
		t.Errorf("a report the store could not write = %d, want 500", code)
	}
	// The claim's next launch commits after the route checked the secret: the store holds no row
	// at the report's launch, and answers unknown.
	writes.before = func(ctx context.Context, token claim.Token) error {
		row, found, err := h.store.ReadClaim(ctx, token)
		if err != nil || !found {
			return errors.Join(err, errors.New("the claim's row is gone"))
		}
		row.Generation++
		return h.store.PutClaim(ctx, supervise.StoredClaim(row))
	}
	if code := post(report(quiet.Add(time.Minute), false)); code != claim.InvalidSecret.Status {
		t.Errorf("a report of a launch the claim left = %d, want %d", code, claim.InvalidSecret.Status)
	}
	if len(hook) != 0 {
		t.Fatalf("writes the store did not take told the hook %+v", hook)
	}
}
