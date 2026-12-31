package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
)

func unreadableReport(t *testing.T) json.RawMessage {
	t.Helper()
	return launcherRequest(t, shimwire.UnreadableReport{File: "/saved/k1.json", Error: "input/output error"})
}

func refusedToTheCommand(t *testing.T) json.RawMessage {
	t.Helper()
	var saved launcherwire.SavedReport
	if err := json.Unmarshal(savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.Body = "" }), &saved); err != nil {
		t.Fatal(err)
	}
	return launcherRequest(t, shimwire.RefusedReport{Report: saved, Status: http.StatusConflict, Answer: `{"code":"RUN_REPORT_LATE","error":"the command heard this"}`})
}

func launcherRequest(t *testing.T, request json.Marshaler) json.RawMessage {
	t.Helper()
	line, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestTheArchitectHearsWhyASavedReportWasRefused(t *testing.T) {
	t.Parallel()
	refused := dispatch.ReportAnswer{Status: http.StatusConflict, Body: []byte(`{"code":"RUN_REPORT_CONFLICT","error":"the task was replaced"}`), Echoed: true}
	saved := func(change func(*launcherwire.SavedReport)) func(*testing.T) json.RawMessage {
		return func(t *testing.T) json.RawMessage { return savedReportFile(t, change) }
	}
	for name, tc := range map[string]struct {
		file func(*testing.T) json.RawMessage
		says []string
	}{
		"by Dispatch": {saved(func(*launcherwire.SavedReport) {}),
			[]string{"implementer", custodyTestIssue, custodyTestAttempt, "RUN_REPORT_CONFLICT", "the task was replaced"}},
		"because the launch is another role's": {saved(func(saved *launcherwire.SavedReport) { saved.Launch = 4 }),
			[]string{"implementer", custodyTestAttempt, "SAVED_REPORT_NOT_THIS_ROLE"}},
		"because its body is no object": {saved(func(saved *launcherwire.SavedReport) { saved.Body = "[]" }),
			[]string{"implementer", custodyTestAttempt, "SAVED_REPORT_NOT_READABLE"}},
		"because the daemon cannot read it": {func(*testing.T) json.RawMessage { return json.RawMessage(`{"kind":"report"}`) },
			[]string{"implementer", custodyTestIssue, "SAVED_REPORT_NOT_READABLE"}},
		"because nobody can read its file": {unreadableReport,
			[]string{"implementer", custodyTestIssue, "/saved/k1.json", "input/output error"}},
		"to the agent's own command": {refusedToTheCommand,
			[]string{"implementer", custodyTestIssue, custodyTestAttempt, "RUN_REPORT_LATE", "the command heard this"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSavedReportRig(t)
			rig.taker.answer = refused
			status, body, err := rig.send(t.Context(), rig.role, tc.file(t))
			if err != nil || status/100 != 4 || body == "" {
				t.Fatalf("got the status %d, the body %q and the error %v, want a final refusal", status, body, err)
			}
			if len(rig.told) != 1 {
				t.Fatalf("the architect heard %q, want one notice", rig.told)
			}
			for _, part := range tc.says {
				if !strings.Contains(rig.told[0], part) {
					t.Errorf("the architect heard %q, want it to hold %q", rig.told[0], part)
				}
			}
		})
	}
}

func TestTheArchitectHearsNothingOfAReportThatDispatchTook(t *testing.T) {
	t.Parallel()
	rig := newSavedReportRig(t)
	if status, _, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(*launcherwire.SavedReport) {})); err != nil || status != http.StatusOK {
		t.Fatalf("got the status %d and the error %v, want Dispatch's receipt", status, err)
	}
	if len(rig.told) != 0 {
		t.Fatalf("the architect heard %q, want nothing", rig.told)
	}
}

func TestARefusalIsFinalOnlyWhenTheArchitectsNoticeIsSaved(t *testing.T) {
	t.Parallel()
	rig := newSavedReportRig(t)
	rig.tellArchitect = func(context.Context, string, string, string) error { return errors.New("the store did not answer") }
	if status, body, err := rig.send(t.Context(), rig.role, unreadableReport(t)); err == nil || status != 0 || body != "" {
		t.Fatalf("got the status %d, the body %q and the error %v, want no answer: the launcher then sends the report again", status, body, err)
	}
}

func TestARestartBetweenTheNoticeAndTheAnswerMakesNoSecondNotice(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	role := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	files := []json.RawMessage{
		unreadableReport(t),
		launcherRequest(t, shimwire.UnreadableReport{File: "/saved/k1.json", Error: "permission denied"}),
		savedReportFile(t, func(*launcherwire.SavedReport) {}),
		refusedToTheCommand(t),
	}
	for range 2 {
		runs := newTaskwayRuns()
		if err := wireAgentReports(runs, dispatch.New("http://127.0.0.1:1", 1, nil), st, quietLogger()); err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if status, _, err := runs.SendReport(t.Context(), role, file); err != nil || status/100 != 4 {
				t.Fatalf("got the status %d and the error %v, want a final refusal", status, err)
			}
		}
	}
	notices := noticesOfKind(t, st.Pool(), custodyTestIssue, "message-refused")
	if len(notices) != 2 {
		t.Fatalf("the architect gets %d notices, want one for each of the two reports: %+v", len(notices), notices)
	}
	for _, notice := range notices {
		if notice.Role != claim.RoleArchitect {
			t.Errorf("the notice goes to %s, want the architect", notice.Role)
		}
	}
}

func TestTheArchitectHearsOnceOfAReportThatDispatchCannotConfirm(t *testing.T) {
	t.Parallel()
	var takes atomic.Bool
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
		if takes.Load() {
			_, _ = io.WriteString(w, `{"id":"r1","status":"accepted"}`)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Dispatch holds no repository ID for acme/app"}`)
	}))
	t.Cleanup(board.Close)
	st, rig := taskCustodyTestStore(t), newSavedReportRig(t)
	rig.dispatch = dispatch.New(board.URL, 1, nil)
	rig.tellArchitect = func(ctx context.Context, issue, key, reason string) error {
		return api.KeepReportNotice(ctx, st.Pool(), record.NewStore(), issue, key, reason, time.Now())
	}
	savedBefore := func(ago time.Duration) json.RawMessage {
		return savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.SavedAt = time.Now().Add(-ago).UTC() })
	}
	heard := func() []record.Notice { return noticesOfKind(t, st.Pool(), custodyTestIssue, "message-refused") }
	young, old := savedBefore(29*time.Minute), savedBefore(31*time.Minute)
	for range 3 {
		if status, _, err := rig.send(t.Context(), rig.role, young); err == nil {
			t.Fatalf("got the final status %d, want none: the launcher then sends the report again", status)
		}
	}
	if early := heard(); len(early) != 0 {
		t.Fatalf("the architect heard %+v of a report that waits for 29 minutes, want nothing yet", early)
	}
	for range 3 {
		if status, _, err := rig.send(t.Context(), rig.role, old); err == nil {
			t.Fatalf("got the final status %d, want none: the launcher then sends the report again", status)
		}
	}
	takes.Store(true)
	if status, _, err := rig.send(t.Context(), rig.role, old); err != nil || status != http.StatusOK {
		t.Fatalf("got the status %d and the error %v after Dispatch could confirm it, want its receipt", status, err)
	}
	told := heard()
	if len(told) != 1 || told[0].Role != claim.RoleArchitect {
		t.Fatalf("the architect heard %+v, want one notice for the report that waited for 31 minutes", told)
	}
	for _, part := range []string{"implementer", custodyTestIssue, custodyTestAttempt, "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE", "Dispatch holds no repository ID for acme/app"} {
		if !strings.Contains(told[0].Reason, part) {
			t.Errorf("the architect heard %q, want it to hold %q", told[0].Reason, part)
		}
	}
}

func TestTheArchitectHearsOfAReportWhoseSendTookAllItsTime(t *testing.T) {
	t.Parallel()
	rig := newSavedReportRig(t)
	rig.taker.err = context.DeadlineExceeded
	tell := rig.tellArchitect
	rig.tellArchitect = func(ctx context.Context, issue, key, reason string) error {
		return errors.Join(ctx.Err(), tell(ctx, issue, key, reason))
	}
	over, done := context.WithCancel(t.Context())
	done()
	if _, _, err := rig.send(over, rig.role, savedReportFile(t, func(*launcherwire.SavedReport) {})); err == nil {
		t.Fatal("got a final answer, and Dispatch gave none")
	}
	if len(rig.told) != 1 || strings.Contains(rig.logged.String(), "context canceled") {
		t.Fatalf("the architect heard %q, want one notice that is saved although the send had no time left; the log: %s", rig.told, rig.logged)
	}
}
