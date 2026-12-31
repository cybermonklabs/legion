package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const savedReportKey = "8e6bf817-2eff-481a-a548-19e2b661c673"

type recordedLaunches struct {
	launches []store.SavedTaskLaunch
	err      error
}

func (r recordedLaunches) AttemptLaunch(_ context.Context, issue, attempt string, launch uint64) (store.SavedTaskLaunch, bool, error) {
	for _, l := range r.launches {
		if l.Issue == issue && l.Attempt == attempt && l.Launch == launch {
			return l, true, r.err
		}
	}
	return store.SavedTaskLaunch{}, false, r.err
}

type sentBody struct{ issue, run, key, body string }

type reportTaker struct {
	answer dispatch.ReportAnswer
	err    error
	sent   []sentBody
}

func (r *reportTaker) SubmitRunReportBody(ctx context.Context, issue, run, key string, body []byte) (dispatch.ReportAnswer, error) {
	r.sent = append(r.sent, sentBody{issue, run, key, string(body)})
	return dispatch.New("http://dispatch.test", dispatchtest.Contract, r).SubmitRunReportBody(ctx, issue, run, key, body)
}

func (r *reportTaker) RoundTrip(request *http.Request) (*http.Response, error) {
	if r.err != nil {
		return nil, r.err
	}
	answer := httptest.NewRecorder()
	if r.answer.Echoed {
		answer.Header().Set(dispatch.IdempotencyKeyHeader, request.Header.Get(dispatch.IdempotencyKeyHeader))
	}
	answer.WriteHeader(r.answer.Status)
	_, _ = answer.Write(r.answer.Body)
	return answer.Result(), nil
}

type savedReportRig struct {
	savedReports
	role   claim.Token
	taker  *reportTaker
	record *recordedLaunches
	told   []string
	logged *bytes.Buffer
}

func newSavedReportRig(t *testing.T) *savedReportRig {
	t.Helper()
	role := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	launch := func(issue string, number uint64, owner claim.Token) store.SavedTaskLaunch {
		return store.SavedTaskLaunch{
			TaskLaunch:      claim.TaskLaunch{Issue: issue, Task: "build", Attempt: custodyTestAttempt, Launch: number},
			TaskLaunchProof: claim.TaskLaunchProof{BindingID: "recorded-binding"}, Claim: owner, Session: "recorded-session",
		}
	}
	rig := &savedReportRig{role: role, taker: &reportTaker{answer: dispatch.ReportAnswer{
		Status: http.StatusOK, Body: []byte("{\"id\": \"r1\", \"status\": \"historical\"}\n"), Echoed: true,
	}}, record: &recordedLaunches{launches: []store.SavedTaskLaunch{
		launch(custodyTestIssue, 3, role),
		launch(custodyTestIssue, 4, mustClaimToken(t, custodyTestIssue, claim.RoleReviewer)),
		launch("LEGION-210", 3, mustClaimToken(t, "LEGION-210", claim.RoleImplementer)),
	}}, logged: &bytes.Buffer{}}
	rig.savedReports = savedReports{launches: rig.record, dispatch: rig.taker, log: slog.New(slog.NewJSONHandler(rig.logged, nil)),
		tellArchitect: func(_ context.Context, _, _, reason string) error {
			rig.told = append(rig.told, reason)
			return nil
		}}
	return rig
}

func savedReportFile(t *testing.T, change func(*launcherwire.SavedReport)) json.RawMessage {
	t.Helper()
	saved := launcherwire.SavedReport{
		Key: savedReportKey, Method: http.MethodPut, Path: "/api/v2/issues/LEGION-999/runs/another/reports",
		Body: `{"summary":"Done.","body":"{}","launch":3,"binding_id":"b"}`, Issue: custodyTestIssue, Attempt: custodyTestAttempt,
		Launch: 3, BindingID: "saved-binding", Session: "saved-session", SavedAt: time.Date(2026, 12, 29, 7, 0, 0, 0, time.UTC),
	}
	change(&saved)
	file, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func TestASavedReportGoesOutUnderItsRecordedLaunch(t *testing.T) {
	t.Parallel()
	rig := newSavedReportRig(t)
	status, body, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(saved *launcherwire.SavedReport) {
		saved.Body = `{"summary":"<b> & more","launch":4,"Launch":5,"binding_id":"another","session":"another","SESSION":"another",` +
			`"\u017fession":"another","after_receipt":"r0","nobody_knows":[1.0]}`
	}))
	if err != nil || status != http.StatusOK || body != string(rig.taker.answer.Body) {
		t.Fatalf("got the status %d, the body %q and the error %v, want Dispatch's own answer", status, body, err)
	}
	if len(rig.taker.sent) != 1 {
		t.Fatalf("Dispatch got %d reports, want one", len(rig.taker.sent))
	}
	sent := rig.taker.sent[0]
	if sent.issue != custodyTestIssue || sent.run != custodyTestAttempt {
		t.Fatalf("the report went to the attempt %s of %s, want the recorded one: %s of %s", sent.run, sent.issue, custodyTestAttempt, custodyTestIssue)
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal([]byte(sent.body), &got); err != nil {
		t.Fatalf("the report went out as %s: %v", sent.body, err)
	}
	facts := map[string]string{}
	for name, value := range got {
		facts[name] = string(value)
	}
	var summary string
	if err := json.Unmarshal(got["summary"], &summary); err != nil || summary != "<b> & more" {
		t.Errorf("the summary went out as %s, want the agent's words", got["summary"])
	}
	delete(facts, "summary")
	if want := map[string]string{
		"launch": "3", "binding_id": `"recorded-binding"`, "session": `"recorded-session"`, "after_receipt": `"r0"`, "nobody_knows": "[1.0]",
	}; !reflect.DeepEqual(facts, want) {
		t.Fatalf("the report went out with %v, want the launch, the binding and the session of the record alone, and each other field as the agent wrote it: %v", facts, want)
	}
}

func TestAReportOfALaunchThatIsNotItsRolesGoesNowhere(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*launcherwire.SavedReport){
		"a launch of another role of the issue": func(saved *launcherwire.SavedReport) { saved.Launch = 4 },
		"a launch of another issue":             func(saved *launcherwire.SavedReport) { saved.Issue = "LEGION-210" },
		"a launch that nobody recorded":         func(saved *launcherwire.SavedReport) { saved.Launch = 5 },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSavedReportRig(t)
			status, body, err := rig.send(t.Context(), rig.role, savedReportFile(t, change))
			if len(rig.taker.sent) != 0 {
				t.Fatalf("Dispatch got the report %+v: one agent reported for another", rig.taker.sent)
			}
			var refusal struct{ Code, Error string }
			if err != nil || status != http.StatusForbidden || json.Unmarshal([]byte(body), &refusal) != nil || refusal.Code == "" || refusal.Error == "" {
				t.Fatalf("got the status %d, the body %q and the error %v, want a final 403 with its reason", status, body, err)
			}
			if !strings.Contains(rig.logged.String(), `"level":"ERROR"`) {
				t.Fatalf("nobody hears of it: the log is %s", rig.logged)
			}
		})
	}
}

func TestEachSendOfASavedReportHasItsOwnKey(t *testing.T) {
	t.Parallel()
	rig := newSavedReportRig(t)
	file := savedReportFile(t, func(*launcherwire.SavedReport) {})
	for range 2 {
		if _, _, err := rig.send(t.Context(), rig.role, file); err != nil {
			t.Fatal(err)
		}
	}
	if len(rig.taker.sent) != 2 {
		t.Fatalf("Dispatch got %d reports, want two", len(rig.taker.sent))
	}
	first, second := rig.taker.sent[0].key, rig.taker.sent[1].key
	if uuid.Validate(first) != nil || first == second || first == savedReportKey || second == savedReportKey {
		t.Fatalf("the sends have the keys %q and %q, want a new one each: the saved key %s was the command's, with another body", first, second, savedReportKey)
	}
}

func TestASavedReportWithoutAFinalAnswerComesAgain(t *testing.T) {
	t.Parallel()
	away := errors.New("connection refused")
	for name, tc := range map[string]struct {
		answer     dispatch.ReportAnswer
		send, read error
		bare       bool
		says       string
		level      string
	}{
		"Dispatch cannot be reached": {send: away, says: "connection refused"},
		"the record cannot be read":  {read: away, says: "connection refused"},
		"Dispatch has an outage": {
			answer: dispatch.ReportAnswer{Status: http.StatusBadGateway, Body: []byte("<html>private</html>")}, says: "502", level: "WARN",
		},
		"something before Dispatch refuses": {
			answer: dispatch.ReportAnswer{Status: http.StatusForbidden, Body: []byte("<html>private</html>")}, says: "403", level: "WARN",
		},
		"Dispatch refuses the login": {
			answer: dispatch.ReportAnswer{Status: http.StatusUnauthorized, Body: []byte(`{"code":"UNAUTHORIZED","error":"no such login"}`)},
			says:   "401", level: "WARN",
		},
		"the record has no session yet": {bare: true, says: "session"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSavedReportRig(t)
			rig.taker.answer, rig.taker.err, rig.record.err = tc.answer, tc.send, tc.read
			if tc.bare {
				rig.record.launches[0].Session = ""
			}
			status, body, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(*launcherwire.SavedReport) {}))
			if err == nil || status != 0 || body != "" || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("got the status %d, the body %q and the error %v, want no answer and an error that says %q", status, body, err, tc.says)
			}
			if (tc.read != nil || tc.bare) && len(rig.taker.sent) != 0 {
				t.Fatalf("Dispatch got %+v although the record does not say whose report it is", rig.taker.sent)
			}
			if tc.level != "" && !strings.Contains(rig.logged.String(), `"level":"`+tc.level+`"`) {
				t.Fatalf("the log is %s, want a line of the level %s", rig.logged, tc.level)
			}
			if strings.Contains(err.Error()+rig.logged.String(), "private") {
				t.Errorf("the page of a proxy is in the error %q or in the log %s", err, rig.logged)
			}
		})
	}
}

func TestARefusalOfTheReportIsFinalAlsoWhenItNamesNoKey(t *testing.T) {
	t.Parallel()
	for code, tc := range map[string]struct {
		status int
		level  string
	}{
		"RUN_REPORT_FORBIDDEN": {http.StatusForbidden, "ERROR"},
		"RUN_REPORT_MISSING":   {http.StatusNotFound, "INFO"},
		"ISSUE_NOT_FOUND":      {http.StatusNotFound, "INFO"},
	} {
		t.Run(code, func(t *testing.T) {
			t.Parallel()
			rig := newSavedReportRig(t)
			rig.taker.answer = dispatch.ReportAnswer{Status: tc.status, Body: []byte(`{"code":"` + code + `","error":"no"}`)}
			status, body, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(*launcherwire.SavedReport) {}))
			if err != nil || status != tc.status || body != string(rig.taker.answer.Body) {
				t.Fatalf("got the status %d, the body %q and the error %v, want Dispatch's refusal: a report that nobody can deliver would hold its task back for ever", status, body, err)
			}
			if !strings.Contains(rig.logged.String(), `"level":"`+tc.level+`"`) {
				t.Fatalf("the log is %s, want a line of the level %s", rig.logged, tc.level)
			}
		})
	}
}

func TestASavedReportWhoseBodyIsNoObjectIsRefused(t *testing.T) {
	t.Parallel()
	for _, body := range []string{"null", "[]", `"text"`, `{"summary":`} {
		rig := newSavedReportRig(t)
		status, answer, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.Body = body }))
		if err != nil || status != http.StatusBadRequest || !strings.Contains(answer, `"code"`) || len(rig.taker.sent) != 0 {
			t.Errorf("the body %s got the status %d, the answer %q and the error %v, and Dispatch got %d reports: want a final 400 and none", body, status, answer, err, len(rig.taker.sent))
		}
	}
}

func TestTheLogSaysWhatBecameOfASavedReport(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		answer dispatch.ReportAnswer
		want   map[string]any
	}{
		"a receipt": {
			answer: dispatch.ReportAnswer{Status: http.StatusOK, Body: []byte(`{"id":"r1","status":"historical"}`), Echoed: true},
			want:   map[string]any{"http": 200.0, "receipt": "r1", "status": "historical"},
		},
		"a refusal": {
			answer: dispatch.ReportAnswer{Status: http.StatusConflict, Body: []byte(`{"code":"RUN_REPORT_CONFLICT","error":"the run is not current"}`), Echoed: true},
			want:   map[string]any{"http": 409.0, "code": "RUN_REPORT_CONFLICT", "reason": "the run is not current"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSavedReportRig(t)
			rig.taker.answer = tc.answer
			if _, _, err := rig.send(t.Context(), rig.role, savedReportFile(t, func(*launcherwire.SavedReport) {})); err != nil {
				t.Fatal(err)
			}
			var line map[string]any
			if err := json.Unmarshal(rig.logged.Bytes(), &line); err != nil {
				t.Fatalf("the log is %q, want one line: %v", rig.logged, err)
			}
			tc.want["level"], tc.want["issue"], tc.want["attempt"], tc.want["launch"] = "INFO", custodyTestIssue, custodyTestAttempt, 3.0
			for name, want := range tc.want {
				if line[name] != want {
					t.Errorf("the log line has the %s %v, want %v: %s", name, line[name], want, rig.logged)
				}
			}
		})
	}
}

func TestTheRunsOfTheDaemonSendASavedReportFromItsStoreToDispatch(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(t.Context(), custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	role := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	launch, err := st.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}, take.TeamRun, role)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(t.Context(), launch, "ses-1"); err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if want := "PUT /api/v2/issues/" + custodyTestIssue + "/runs/" + custodyTestAttempt + "/reports"; r.Method+" "+r.URL.Path != want {
			t.Errorf("Dispatch got %s %s, want %s", r.Method, r.URL.Path, want)
		}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Error(err)
		}
		w.Header().Set("Idempotency-Key", r.Header.Get("Idempotency-Key"))
		_, _ = w.Write([]byte(`{"id":"r1","status":"accepted"}`))
	}))
	defer server.Close()

	runs := newTaskwayRuns()
	file := savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.Launch = 1 })
	if status, _, err := runs.SendReport(t.Context(), role, file); !errors.Is(err, errReportsUnwired) {
		t.Fatalf("a daemon that cannot send a report yet gave the status %d and the error %v, want errReportsUnwired", status, err)
	}
	if err := wireAgentReports(runs, dispatch.New(server.URL, 1, server.Client().Transport), st, quietLogger()); err != nil {
		t.Fatal(err)
	}
	status, body, err := runs.SendReport(t.Context(), role, file)
	if err != nil || status != http.StatusOK || body != `{"id":"r1","status":"accepted"}` {
		t.Fatalf("got the status %d, the body %q and the error %v, want Dispatch's receipt", status, body, err)
	}
	if got["session"] != "ses-1" || got["binding_id"] != launch.BindingID || got["launch"] != 1.0 || got["summary"] != "Done." {
		t.Fatalf("Dispatch got %v, want the report under the recorded launch %+v", got, launch)
	}
}
