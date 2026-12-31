package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	answer        dispatch.ReportAnswer
	err           error
	sent          []sentBody
	snapshot      dispatch.WorkflowSnapshot
	snapshotErr   error
	snapshotReads int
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

func (r *reportTaker) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	r.snapshotReads++
	if r.snapshot.Issue != "" && issue != r.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("read workflow for %s, want %s", issue, r.snapshot.Issue)
	}
	return r.snapshot, r.snapshotErr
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
	rig.savedReports = savedReports{
		launches: rig.record, dispatch: rig.taker, log: slog.New(slog.NewJSONHandler(rig.logged, nil)),
		tellArchitect: func(_ context.Context, _, _, reason string) error {
			rig.told = append(rig.told, reason)
			return nil
		},
		now: time.Now, keepNotice: func(context.Context, string, string, string, time.Time) error { return nil },
		noticeProcessed: func(context.Context, string) (bool, error) { return false, nil },
	}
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

func savedReportNoticeLaunch(t *testing.T) (*store.Store, store.SavedTaskLaunch) {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	role := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	key := claim.TaskLaunch{Issue: custodyTestIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1}
	launch, err := st.ReserveTaskLaunch(ctx, key, take.TeamRun, role)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskSession(ctx, launch, "reporting-session"); err != nil {
		t.Fatal(err)
	}
	launch.Session = "reporting-session"
	return st, launch
}

func savedReportNotices(t *testing.T, st *store.Store) []record.Notice {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select issue, payload from outbox where kind = 'notice'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var notices []record.Notice
	for rows.Next() {
		row := record.OutboxRow{Kind: record.OutboxKindNotice}
		if err := rows.Scan(&row.Issue, &row.Payload); err != nil {
			t.Fatal(err)
		}
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatal(err)
		}
		if row.Issue != custodyTestIssue {
			t.Errorf("the notice went to %s, want %s", row.Issue, custodyTestIssue)
		}
		notices = append(notices, decoded.(record.Notice))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return notices
}

func savedReportNoticeRuns(t *testing.T, st *store.Store, target *reportTaker, now func() time.Time) *taskwayRuns {
	t.Helper()
	runs := newTaskwayRuns()
	if err := wireAgentReports(runs, reportTestClient{reportTaker: target}, st, quietLogger()); err != nil {
		t.Fatal(err)
	}
	runs.reports.now = now
	return runs
}

func TestSavedReportPullWaitNoticeSurvivesDaemonRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, launch := savedReportNoticeLaunch(t)
	key, role := launch.TaskLaunch, launch.Claim
	savedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := savedAt
	file := savedReportFile(t, func(saved *launcherwire.SavedReport) {
		saved.Launch, saved.SavedAt = 1, savedAt
		saved.Body = `{"summary":"Done.","pull_request":{"repository":"acme/widgets","number":17}}`
	})
	missing := dispatch.ReportAnswer{Status: http.StatusServiceUnavailable,
		Body: []byte(`{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Waiting for the pull identity"}`)}
	target := &reportTaker{answer: missing}
	restart := func() *taskwayRuns { return savedReportNoticeRuns(t, st, target, func() time.Time { return now }) }
	runs := restart()
	pending := func() error {
		t.Helper()
		status, body, err := runs.SendReport(ctx, role, file)
		if err == nil || status != 0 || body != "" {
			t.Fatalf("temporary answer settled the report: status=%d body=%s err=%v", status, body, err)
		}
		return err
	}
	notices := func(stage string, want int) {
		t.Helper()
		got := savedReportNotices(t, st)
		for _, notice := range got {
			message := notice.Reason
			if notice.Kind != "message-refused" || notice.Role != claim.RoleArchitect {
				t.Errorf("wrong notice kind or recipient: %+v", notice)
			}
			if !strings.HasPrefix(message, "Check whether task ") {
				t.Errorf("a late notice does not first ask whether the task has an accepted report: %s", message)
			}
			for _, fact := range []string{custodyTestIssue, key.Task, key.Attempt, "acme/widgets#17", "10m", "Waiting for the pull identity"} {
				if !strings.Contains(message, fact) {
					t.Errorf("notice omits %q: %s", fact, message)
				}
			}
		}
		if len(got) != want {
			t.Fatalf("%s: got %d notices, want %d", stage, len(got), want)
		}
	}
	unreadable := errors.New("workflow unavailable")
	target.snapshotErr = unreadable
	now = savedAt.Add(10*time.Minute - time.Second)
	if err := pending(); errors.Is(err, unreadable) {
		t.Fatalf("a wait shorter than ten minutes read the workflow: %v", err)
	}
	notices("before ten minutes", 0)
	now = savedAt.Add(10 * time.Minute)
	target.answer = dispatch.ReportAnswer{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"DISPATCH_UNAVAILABLE"}`)}
	if err := pending(); errors.Is(err, unreadable) {
		t.Fatalf("an unrelated 503 read the workflow: %v", err)
	}
	notices("a different 503", 0)
	target.answer, target.err = missing, errors.New("lost reply")
	pending()
	notices("a lost reply", 0)
	target.err = nil
	if _, err := st.Pool().Exec(ctx, `alter table processed_events rename to saved_report_test_processed_events`); err != nil {
		t.Fatal(err)
	}
	var cause *pgconn.PgError
	if err := pending(); !errors.As(err, &cause) || cause.Code != "42P01" {
		t.Fatalf("got %v, want the PostgreSQL error from checking the wait marker", err)
	}
	if target.snapshotReads != 0 {
		t.Fatalf("read the workflow %d times before the wait marker check succeeded, want zero reads", target.snapshotReads)
	}
	notices("wait marker check failed", 0)
	if _, err := st.Pool().Exec(ctx, `alter table saved_report_test_processed_events rename to processed_events`); err != nil {
		t.Fatal(err)
	}
	if err := pending(); !errors.Is(err, unreadable) || !strings.Contains(err.Error(), "read the workflow") {
		t.Fatalf("got %v, want the trouble reading the workflow before queuing a wait notice", err)
	}
	notices("workflow read failed", 0)
	target.snapshotErr = nil
	target.snapshot = dispatch.WorkflowSnapshot{Issue: key.Issue, Attempts: []dispatch.WorkflowAttempt{
		{ID: key.Attempt, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: key.Launch, Session: launch.Session}}},
	}}
	tag, err := st.Pool().Exec(ctx, `update task_agent_launches set ended_at = $4 where issue = $1 and attempt = $2 and launch = $3`,
		key.Issue, key.Attempt, key.Launch, now)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the end of the launch's local process: %v, %v", tag, err)
	}
	pending()
	notices("at ten minutes with the local process ended", 1)
	runs = restart()
	pending()
	notices("after restart", 1)
	target.snapshotErr = unreadable
	target.answer = dispatch.ReportAnswer{Status: http.StatusOK, Echoed: true, Body: []byte(`{"id":"receipt","status":"accepted"}`)}
	if status, body, err := runs.SendReport(ctx, role, file); status != http.StatusOK || body != string(target.answer.Body) || err != nil {
		t.Fatalf("the report did not settle when the event arrived: status=%d body=%s err=%v", status, body, err)
	}
	notices("after acceptance", 1)
	for _, send := range target.sent {
		var submission struct {
			Launch    uint64
			BindingID string `json:"binding_id"`
			Session   string
			Pull      struct {
				Repository string
				Number     int
			} `json:"pull_request"`
		}
		if err := json.Unmarshal([]byte(send.body), &submission); err != nil {
			t.Fatal(err)
		}
		if send.issue != key.Issue || send.run != key.Attempt || submission.Launch != key.Launch ||
			submission.BindingID != launch.BindingID || submission.Session != "reporting-session" ||
			submission.Pull.Repository != "acme/widgets" || submission.Pull.Number != 17 {
			t.Errorf("a retry changed the saved report: %+v", send)
		}
	}
}

func TestSavedReportPullWaitReadsWorkflowOnce(t *testing.T) {
	t.Parallel()
	st, launch := savedReportNoticeLaunch(t)
	savedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	now := savedAt.Add(10 * time.Minute)
	target := &reportTaker{
		answer: dispatch.ReportAnswer{Status: http.StatusServiceUnavailable,
			Body: []byte(`{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Waiting for the pull identity"}`)},
		snapshot: dispatch.WorkflowSnapshot{Issue: launch.Issue, Attempts: []dispatch.WorkflowAttempt{
			{ID: launch.Attempt, Current: true, Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: launch.Session}}},
		}},
	}
	file := savedReportFile(t, func(saved *launcherwire.SavedReport) {
		saved.Launch, saved.SavedAt = launch.Launch, savedAt
	})
	restart := func() *taskwayRuns {
		return savedReportNoticeRuns(t, st, target, func() time.Time { return now })
	}
	send := func(runs *taskwayRuns) {
		t.Helper()
		status, body, err := runs.SendReport(t.Context(), launch.Claim, file)
		if status != 0 || body != "" || err == nil || err.Error() != "no final answer of Dispatch: 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE Waiting for the pull identity" {
			t.Fatalf("got status=%d body=%q err=%v, want the pending report answer", status, body, err)
		}
	}
	runs := restart()
	send(runs)
	if notices := savedReportNotices(t, st); len(notices) != 1 {
		t.Fatalf("first send queued %v, want one architect wait notice", notices)
	}
	var marked bool
	if err := st.Pool().QueryRow(t.Context(), `select exists (
		select 1 from processed_events where source = 'dispatch-saved-report-notice' and event_id = $1
	)`, "pull-wait/"+savedReportKey).Scan(&marked); err != nil || !marked {
		t.Fatalf("read the saved report's wait marker: present=%t err=%v", marked, err)
	}
	now = now.Add(time.Minute)
	send(runs)
	send(restart())
	if len(target.sent) != 3 {
		t.Fatalf("made %d submission attempts, want three", len(target.sent))
	}
	if target.snapshotReads != 1 {
		t.Fatalf("read the workflow %d times, want one read across three sends", target.snapshotReads)
	}
	if notices := savedReportNotices(t, st); len(notices) != 1 {
		t.Fatalf("three sends queued %v, want one architect wait notice", notices)
	}
}

func TestSavedReportWithInvalidKeyDoesNotQueueWaitNotice(t *testing.T) {
	t.Parallel()
	st, launch := savedReportNoticeLaunch(t)
	savedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	target := &reportTaker{answer: dispatch.ReportAnswer{Status: http.StatusServiceUnavailable,
		Body: []byte(`{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Waiting for the pull identity"}`)}}
	runs := savedReportNoticeRuns(t, st, target, func() time.Time { return savedAt.Add(10 * time.Minute) })
	file := savedReportFile(t, func(saved *launcherwire.SavedReport) {
		saved.Key, saved.Launch, saved.SavedAt = "not-a-uuid", launch.Launch, savedAt
	})
	status, body, err := runs.SendReport(t.Context(), launch.Claim, file)
	if status != 0 || body != "" || err == nil || err.Error() != "no final answer of Dispatch: 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE Waiting for the pull identity" {
		t.Fatalf("got status=%d body=%q err=%v, want the pending report answer", status, body, err)
	}
	if len(target.sent) != 1 {
		t.Fatalf("made %d submission attempts, want one", len(target.sent))
	}
	if target.snapshotReads != 0 {
		t.Errorf("read the workflow %d times with an invalid saved report key, want zero reads", target.snapshotReads)
	}
	if notices := savedReportNotices(t, st); len(notices) != 0 {
		t.Errorf("queued %v with an invalid saved report key, want no notices", notices)
	}
}

func TestSavedReportRefusalNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		answer    dispatch.ReportAnswer
		change    func(*launcherwire.SavedReport)
		wantCode  string
		wantHTTP  int
		wantWords string
	}{
		{
			name: "correction refused",
			answer: dispatch.ReportAnswer{Status: http.StatusConflict, Echoed: true,
				Body: []byte(`{"code":"RUN_REPORT_CONFLICT","error":"a correction must identify the latest returned receipt for this launch"}`)},
			wantCode: "RUN_REPORT_CONFLICT", wantHTTP: http.StatusConflict,
			wantWords: "a correction must identify the latest returned receipt for this launch",
		},
		{
			name: "losing correction",
			answer: dispatch.ReportAnswer{Status: http.StatusConflict, Echoed: true,
				Body: []byte(`{"code":"RUN_REPORT_CONFLICT","error":"this submission already holds different report facts"}`)},
			wantCode: "RUN_REPORT_CONFLICT", wantHTTP: http.StatusConflict,
		},
		{
			name:     "unreadable body of a recorded launch",
			change:   func(saved *launcherwire.SavedReport) { saved.Body = "[]" },
			wantCode: "SAVED_REPORT_NOT_READABLE", wantHTTP: http.StatusBadRequest,
			wantWords: "SAVED_REPORT_NOT_READABLE",
		},
		{
			name:     "untrusted issue",
			change:   func(saved *launcherwire.SavedReport) { saved.Issue = "LEGION-210" },
			wantCode: "SAVED_REPORT_NOT_THIS_ROLE", wantHTTP: http.StatusForbidden,
			wantWords: "SAVED_REPORT_NOT_THIS_ROLE",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, launch := savedReportNoticeLaunch(t)
			target := &reportTaker{answer: tc.answer, snapshotErr: errors.New("workflow read is unavailable")}
			runs := savedReportNoticeRuns(t, st, target, time.Now)
			file := savedReportFile(t, func(saved *launcherwire.SavedReport) {
				saved.Launch = launch.Launch
				if tc.change != nil {
					tc.change(saved)
				}
			})
			status, body, err := runs.SendReport(t.Context(), launch.Claim, file)
			var answer struct{ Code string }
			if err != nil || status != tc.wantHTTP || json.Unmarshal([]byte(body), &answer) != nil || answer.Code != tc.wantCode {
				t.Fatalf("got status=%d body=%q err=%v, want final %d %s", status, body, err, tc.wantHTTP, tc.wantCode)
			}
			if tc.answer.Body != nil && body != string(tc.answer.Body) {
				t.Fatalf("the launcher got %q, want Dispatch's answer %s", body, tc.answer.Body)
			}
			notices := savedReportNotices(t, st)
			if tc.wantWords == "" {
				if len(notices) != 0 {
					t.Fatalf("queued %v, want no architect notice", notices)
				}
			} else if len(notices) != 1 || notices[0].Kind != "message-refused" || notices[0].Role != claim.RoleArchitect ||
				!strings.Contains(notices[0].Reason, tc.wantWords) || !strings.Contains(notices[0].Reason, launch.Attempt) {
				t.Fatalf("queued %v, want one architect notice naming %q and attempt %s", notices, tc.wantWords, launch.Attempt)
			}
		})
	}
}

func TestSavedReportNoticeWriteFailureKeepsReportPending(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, launch := savedReportNoticeLaunch(t)
	target := &reportTaker{answer: dispatch.ReportAnswer{Status: http.StatusBadRequest, Echoed: true,
		Body: []byte(`{"code":"RUN_REPORT_INPUT","error":"summary is required"}`)}}
	runs := savedReportNoticeRuns(t, st, target, time.Now)
	file := savedReportFile(t, func(saved *launcherwire.SavedReport) { saved.Launch = launch.Launch })
	if _, err := st.Pool().Exec(ctx, `alter table outbox add constraint test_refuse_notice check (kind <> 'notice')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		status, body, err := runs.SendReport(ctx, launch.Claim, file)
		var cause *pgconn.PgError
		if status != 0 || body != "" || !errors.As(err, &cause) || cause.Code != "23514" || cause.ConstraintName != "test_refuse_notice" {
			t.Fatalf("got status=%d body=%q err=%v, want a retry carrying the PostgreSQL notice write error", status, body, err)
		}
	}
	if notices := savedReportNotices(t, st); len(notices) != 0 {
		t.Fatalf("queued %v despite the notice write failure", notices)
	}
	if _, err := st.Pool().Exec(ctx, `alter table outbox drop constraint test_refuse_notice`); err != nil {
		t.Fatal(err)
	}
	if status, body, err := runs.SendReport(ctx, launch.Claim, file); err != nil || status != http.StatusBadRequest || body != string(target.answer.Body) {
		t.Fatalf("after notice writes resumed, got status=%d body=%q err=%v, want Dispatch's final refusal", status, body, err)
	}
	if notices := savedReportNotices(t, st); len(notices) != 1 || !strings.Contains(notices[0].Reason, "summary is required") {
		t.Fatalf("queued %v after retry, want the architect's refusal notice", notices)
	}
}

func TestSavedReportPullWaitNoticeChecksLaunchInDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		retired   bool
		receipt   string
		wantCount int
	}{
		{name: "retired", retired: true},
		{name: "returned receipt allows a correction", receipt: "returned", wantCount: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, launch := savedReportNoticeLaunch(t)
			savedAt := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
			const receiptID = "d8aa06d2-2a82-4657-a110-09508bcdfa8b"
			attempt := dispatch.WorkflowAttempt{ID: launch.Attempt, Current: true,
				Launches: []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: launch.Session, Retired: tc.retired}}}
			if tc.receipt != "" {
				attempt.Report = &report.Receipt{ID: receiptID, Issue: launch.Issue, Run: launch.Attempt,
					Launch: launch.Launch, Session: launch.Session, Status: tc.receipt}
			}
			// Dispatch can settle the launch between the report's 503 and the workflow read.
			target := &reportTaker{
				answer:   dispatch.ReportAnswer{Status: http.StatusServiceUnavailable, Body: []byte(`{"code":"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE","error":"Waiting for the pull identity"}`)},
				snapshot: dispatch.WorkflowSnapshot{Issue: launch.Issue, Attempts: []dispatch.WorkflowAttempt{attempt}},
			}
			runs := savedReportNoticeRuns(t, st, target, func() time.Time { return savedAt.Add(10 * time.Minute) })
			file := savedReportFile(t, func(saved *launcherwire.SavedReport) {
				saved.Launch, saved.SavedAt = launch.Launch, savedAt
				if tc.receipt == "returned" {
					saved.Body = `{"summary":"Corrected.","after_receipt":"` + receiptID + `"}`
				}
			})
			status, body, err := runs.SendReport(t.Context(), launch.Claim, file)
			if status != 0 || body != "" || err == nil || err.Error() != "no final answer of Dispatch: 503 RUN_REPORT_PULL_IDENTITY_UNAVAILABLE Waiting for the pull identity" {
				t.Fatalf("got status=%d body=%q err=%v, want the original pending report answer", status, body, err)
			}
			if notices := savedReportNotices(t, st); len(notices) != tc.wantCount {
				t.Fatalf("queued %v, want %d architect wait notices", notices, tc.wantCount)
			}
		})
	}
}

type reportTestClient struct {
	dispatch.Client
	*reportTaker
}
