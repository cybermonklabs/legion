package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

func routedOutbox(t *testing.T, logged *bytes.Buffer, now func() time.Time) (*outbox, *controllerRoleListener) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner := &outbox{log: slog.New(slog.NewJSONHandler(logged, nil)), pool: pool, dispatchProject: "LEGION",
		records: record.NewStore(), notices: notify.New(server.URL, ""), project: "legion", now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
	return runner, listener
}

func alertLines(t *testing.T, logged *bytes.Buffer) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logged.String(), alertline.Message), func(entry map[string]any) bool {
		return entry["msg"] != alertline.Message
	})
}

func TestQueuedControllerCopiesLeaveExplicitRoleMessagesDeliverable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := time.Now().UTC()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	for _, input := range []struct{ issue, payload string }{
		{"LEGION", `{"kind":"tick"}`},
		{"LEGION-1", `{"kind":"held","role":"architect","reason":"old copy"}`},
		{"LEGION-2", `{"kind":"parked-decision","decision":"design-changes-requested","root":"LEGION-2","ref":"dispatch://LEGION-2/spec","actor":"user:alice","version":3}`},
		{"LEGION-4", `{"kind":"workspace-taken","obsolete_context":"from a previous daemon"}`},
	} {
		enqueueOutbox(t, runner.pool, runner.records, record.OutboxRow{
			Kind: "controller_notice", Issue: input.issue, Payload: json.RawMessage(input.payload), CreatedAt: clock, NextAt: clock,
		})
	}
	if _, err := runner.pool.Exec(ctx, `update outbox set first_publish = jsonb_build_object(
		'message', 'held on LEGION-1', 'payload', '{"kind":"held","origin":"daemon","class":"escalation","key":"legion-outbox:2"}',
		'dedupe_key', 'legion-outbox:2') where issue = 'LEGION-1'`); err != nil {
		t.Fatalf("seed the previous daemon's first publication: %v", err)
	}
	if _, err := runner.pool.Exec(ctx, `update outbox set first_publish = '{"dedupe_key":"legion-outbox:4"}'
		where issue = 'LEGION-4'`); err != nil {
		t.Fatalf("seed an incomplete first publication on the retired row: %v", err)
	}
	const message = "tick on LEGION"
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-3",
		record.RoleMessage{Role: legionController, Body: message}, clock))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
	published := listener.publishes()
	if len(published) != 1 || published[0].Topic != controllerRoleTopic || published[0].Message != message ||
		published[0].Payload == nil || *published[0].Payload != `"tick on LEGION"` {
		t.Fatalf("published %+v, want only the explicit role message", published)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("outbox holds %d rows, want every due row consumed", rows)
	}
}

func TestFourQueuedIssueFactsReachTheirArchitect(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	worker := mustClaimToken(t, issue, claim.RoleImplementer)
	for _, input := range []record.ControllerNotice{
		{Kind: record.CoreObligationControllerNotice, Reason: "The owner can change the refused step's role.",
			Obligation: &record.ObligationRef{Kind: "step", Subject: issue, Episode: 2}},
		{Kind: record.ProductionCheckHeldNotice, Role: claim.RoleTester, Reason: "The production check could not start."},
		{Kind: record.PodWaitHeldNotice, Role: claim.RoleImplementer, Reason: "The implementer is waiting for the pod."},
		{Kind: record.UpdateStalledNotice, Reason: "The pod replacement did not finish.",
			Update: &record.UpdateStalled{Round: "pod:old", Pod: "old", Waiting: []record.UpdateWaiting{
				{Claim: string(worker), Role: claim.RoleImplementer, State: "working"},
			}}},
	} {
		t.Run(string(input.Kind), func(t *testing.T) {
			publisher := &holderPublisher{}
			publisher.holdBy(func() string { return "ses_architect" })
			runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_architect")
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, issue, input, time.Now()))
			if tag, err := pool.Exec(t.Context(), `update outbox set first_publish = jsonb_build_object(
				'message', 'old controller copy', 'payload', '{"kind":"old-controller-copy"}',
				'dedupe_key', 'old-controller-key', 'topic', $1::text) where issue = $2 and kind = 'controller_notice'`, controllerRoleTopic, issue); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("seed one old controller publication: %v (%v)", tag, err)
			}
			// A cutover can settle the original row before the architect's row runs.
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			attempts, delivered := publisher.snapshot()
			if attempts != 1 || len(delivered) != 1 || delivered[0].topic != architectTopic(t, issue) {
				t.Fatalf("%s made %d attempts and delivered %+v, want one notice at %s", input.Kind, attempts, delivered, architectTopic(t, issue))
			}
			got, ok := delivered[0].payload.(record.Notice)
			if !ok || got.Kind != input.Kind || got.Reason != input.Reason || got.Role != input.Role ||
				!reflect.DeepEqual(got.Obligation, input.Obligation) || !reflect.DeepEqual(got.Update, input.Update) {
				t.Fatalf("the architect received %+v, want %+v", delivered[0].payload, input)
			}
			if rows := outboxRows(t, pool); rows != 0 {
				t.Fatalf("outbox has %d rows after receipt, want zero", rows)
			}
		})
	}
}

func TestAQueuedControllerNoticeWithNoKindIsRejected(t *testing.T) {
	t.Parallel()
	row := record.OutboxRow{Kind: "controller_notice", Payload: json.RawMessage(`{"reason":"missing discriminator"}`)}
	if err := (&outbox{}).execute(t.Context(), row); err == nil || !strings.Contains(err.Error(), "has no kind") {
		t.Fatalf("execute a controller notice without its kind = %v, want a validation error", err)
	}
}

func TestQueuedStoreFaultsAreLoggedWithoutSendingAnAlert(t *testing.T) {
	t.Parallel()
	for _, input := range []struct{ kind, payload, role, phase, reason string }{
		{"claim-write-refused", `{"kind":"claim-write-refused","role":"architect","reason":"23514 refused generation 3"}`,
			"architect", "", "23514 refused generation 3"},
		{"session-store-fault", `{"kind":"session-store-fault","role":"tester","phase":"testing","reason":"lookup timed out"}`,
			"tester", "testing", "lookup timed out"},
	} {
		t.Run(input.kind, func(t *testing.T) {
			var logged bytes.Buffer
			clock := time.Now().UTC()
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			topic := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, &logged, topic)
			enqueueOutbox(t, runner.pool, runner.records, record.OutboxRow{
				Kind: "controller_notice", Issue: "LEGION-208", Payload: json.RawMessage(input.payload), CreatedAt: clock, NextAt: clock,
			})
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if tries, _ := topic.state(); tries != 0 {
				t.Fatalf("the fleet topic saw %d attempts for %s, want none", tries, input.kind)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("attempted to publish on %v, want no controller copy", got)
			}
			lines := loggedMessages(t, logged.String(), "outbox recorded a store fault")
			if len(lines) != 1 || lines[0]["kind"] != input.kind || lines[0]["issue"] != "LEGION-208" ||
				lines[0]["role"] != input.role || lines[0]["phase"] != input.phase || lines[0]["reason"] != input.reason {
				t.Fatalf("logged %v, want the fault naming LEGION-208, the %s in %q and %q", lines, input.role, input.phase, input.reason)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("outbox holds %d rows after recording the fault, want none", rows)
			}
		})
	}
}

func TestRootStallRecoveryFailureOnlyReachesTheDaemonLog(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	topic := &pubsubStandin{}
	runner.alerts = alertRouteTo(t, &logged, topic)
	root := retroRunningTree()
	putOutboxIssue(t, runner.pool, runner.records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, root.Key, claim.RoleArchitect)
	const session, secret = "ses_stuck_root", "stall-report-fixture-secret"
	capability := sha256.Sum256([]byte(secret))
	c := supervise.Claim{Token: token, Project: "legion", Issue: root.Key, Tree: root.Key, Role: claim.RoleArchitect,
		State: supervise.StateWorking, Generation: 3, Session: session, SessionFile: sessionFileOf(session), CapabilityHash: capability[:]}
	if _, _, err := createPinnedForTest(t, sup, ctx, c); err != nil {
		t.Fatal(err)
	}
	handler := api.NewServer("127.0.0.1", 0, api.Options{Supervisor: sup, Project: "legion", DispatchProject: "LEGION",
		Pool: runner.pool, Record: runner.records, Log: runner.log}).Handler
	const route = "/legion/v1/claims/activity"
	report := func(generation int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{
			"claimToken": token, "sessionId": session, "secret": secret,
			"activity":      map[string]any{"at": time.Now().UTC(), "backgroundWork": map[string]any{"running": false, "kinds": []string{}}, "phase": map[string]any{"nextReminderAt": nil}},
			"stallRecovery": map[string]any{"generation": generation, "toolCallId": "native-recovery-stuck", "tool": "bash", "deadlineMs": 1000, "graceMs": 100, "openMs": 2000},
		})
		if err != nil {
			t.Fatal(err)
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodPost, route, bytes.NewReader(body)))
		return response
	}
	for range 2 {
		if response := report(3); response.Code != http.StatusNoContent {
			t.Fatalf("the watchdog report answered HTTP %d, want 204: %s", response.Code, response.Body)
		}
	}
	if response := report(2); response.Code != http.StatusConflict {
		t.Fatalf("an earlier launch's report answered HTTP %d, want 409: %s", response.Code, response.Body)
	}
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	tries, messages := topic.state()
	if tries != 0 || len(messages) != 0 {
		t.Fatalf("the operational alert topic saw %d attempts and %v, want none", tries, messages)
	}
	lines := loggedMessages(t, logged.String(), "api: root architect stall recovery failed")
	if len(lines) != 1 || lines[0]["issue"] != root.Key || lines[0]["claim"] != string(token) || lines[0]["session"] != session {
		t.Fatalf("the stall recovery logs are %+v, want one for claim %s at %s in %s", lines, token, root.Key, session)
	}
	reason := fmt.Sprint(lines[0]["reason"])
	for _, evidence := range []string{"native-recovery-stuck", "bash", session, "2000 ms", "1000 ms", "100 ms"} {
		if !strings.Contains(reason, evidence) {
			t.Errorf("the stall recovery log %q omits %q", reason, evidence)
		}
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("attempted to tell %v, want the daemon log only", got)
	}
}

func TestAQueuedStallStoppedNoticeOnlyReachesTheDaemonLog(t *testing.T) {
	t.Parallel()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, time.Now)
	topic := &pubsubStandin{}
	runner.alerts = alertRouteTo(t, &logged, topic)
	const issue, reason = "LEGION-208", "Bash call native-recovery-stuck exceeded its grace period"
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue,
		record.ControllerNotice{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: reason}, time.Now()))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if tries, _ := topic.state(); tries != 0 {
		t.Fatalf("the queued stall notice made %d alert attempts, want none", tries)
	}
	if topics := listener.attemptedTopics(); len(topics) != 0 {
		t.Fatalf("the queued stall notice attempted role topics %v, want none", topics)
	}
	lines := loggedMessages(t, logged.String(), "outbox recorded a stalled recovery")
	if len(lines) != 1 || lines[0]["issue"] != issue || lines[0]["reason"] != reason {
		t.Fatalf("the queued stall notice logged %+v, want one log for %s with %q", lines, issue, reason)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Fatalf("the logged stall notice left %d outbox rows, want none", rows)
	}
}

var alertKinds = []record.ControllerNotice{
	{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "silent 3,600 s past its bound; the stop was not confirmed"},
}

func TestAnAlertWithAnAlertTopicReachesNoController(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			topic := &pubsubStandin{}
			runner.alerts = alertRouteTo(t, &logged, topic)
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
			id := noticeRowID(t, runner.pool)
			key := fmt.Sprintf("outbox/%d/%d", id, rowCreatedAt(t, runner.pool, id).UnixMicro())
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("published to %v, want an alert to reach no controller", got)
			}
			_, messages := topic.state()
			if len(messages) != 1 || messages[0]["summary"] == "" {
				t.Fatalf("the alert topic took %v, want the alert once", messages)
			}
			if got := messages[0]["key"]; got != "legion/LEGION/"+key {
				t.Errorf("the alert topic's message has the key %v, want legion/LEGION/%s: the row's id and created_at", got, key)
			}
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, time.Now()); err != nil || found {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			lines := alertLines(t, &logged)
			if len(lines) != 1 {
				t.Fatalf("logged the alert lines %v, want one", lines)
			}
			want := map[string]any{"level": "WARN", "project": "LEGION", "kind": string(notice.Kind), "issue": "LEGION-208", "key": key}
			for key, value := range want {
				if lines[0][key] != value {
					t.Errorf("the alert line's %s is %v, want %v", key, lines[0][key], value)
				}
			}
			if text, _ := lines[0]["text"].(string); !strings.Contains(text, notice.Reason) {
				t.Errorf("the alert line's text is %q, want it to carry the reason %q whole", text, notice.Reason)
			}
			if notice.Role != "" && lines[0]["role"] != string(notice.Role) {
				t.Errorf("the alert line's role is %v, want %s", lines[0]["role"], notice.Role)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows once the alert was published, want none", rows)
			}
			if failed := loggedMessages(t, logged.String(), alertline.NoRecipientMessage); len(failed) != 0 {
				t.Fatalf("logged %v, want no line that the alert reached no one: the topic took it", failed)
			}
		})
	}
}

func TestARebuiltProjectsAlertWithNoAlertTopicReachesNoOneAndSaysSo(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			route, err := alertline.NewRoute(context.Background(), runner.log, "LEGION", "")
			if err != nil {
				t.Fatalf("NewRoute with no topic: %v", err)
			}
			runner.alerts = route
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("published to %v, want a rebuilt project's alert to reach no controller", got)
			}
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, time.Now()); err != nil || found {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			lines := alertLines(t, &logged)
			if len(lines) != 1 || lines[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged the alert lines %v, want the alert's one", lines)
			}
			if text, _ := lines[0]["text"].(string); !strings.Contains(text, notice.Reason) {
				t.Errorf("the alert line's text is %q, want it to carry the reason %q whole", text, notice.Reason)
			}
			failed := loggedMessages(t, logged.String(), alertline.NoRecipientMessage)
			if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged %v, want one line at ERROR that the alert reached no one", failed)
			}
			undelivered := loggedMessages(t, logged.String(), "outbox alert finished undelivered")
			if len(undelivered) != 1 || undelivered[0]["level"] != "ERROR" || undelivered[0]["kind"] != string(notice.Kind) {
				t.Fatalf("logged %v, want one line at ERROR that the row finished undelivered, a refused finish and not a delivery", undelivered)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows after the alert reached no one, want the row ended, not held for a retry no topic answers", rows)
			}
		})
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	pool := isolatedOutboxPool(t)
	const key = "legion-outbox:1:1796011200000000"
	const payload = `{"kind":"tick","origin":"daemon","class":"wake","key":"` + key + `","reason":"Review the next admission batch"}`
	if err := store.RetainControllerNotice(t.Context(), pool, "LEGION", 1, "LEGION", []byte(payload), clock); err != nil {
		t.Fatalf("seed the previous daemon's publication: %v", err)
	}
	for _, tc := range []struct {
		name, project string
		at            time.Time
		want          int
	}{
		{"same project", "LEGION", clock, http.StatusOK},
		{"another project", "ACME", clock, http.StatusNotFound},
		{"expired", "LEGION", clock.Add(73 * time.Hour), http.StatusNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			grants := credential.New(nil)
			grant, err := grants.MintController("ses_controller", 1)
			if err != nil {
				t.Fatal(err)
			}
			handler := api.NewServer("127.0.0.1", 0, api.Options{
				Pool: pool, Project: strings.ToLower(tc.project), DispatchProject: tc.project,
				Grants: grants, Now: func() time.Time { return tc.at },
			}).Handler
			body, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: key})
			if err != nil {
				t.Fatal(err)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequestWithContext(t.Context(), http.MethodPost,
				"/legion/v1/controller/notice", bytes.NewReader(body)))
			if response.Code != tc.want {
				t.Fatalf("read notice: got %d %s, want %d", response.Code, response.Body, tc.want)
			}
			if tc.want == http.StatusOK {
				var answer api.ControllerNoticeResponse
				var notice markedNotice
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil {
					t.Fatal(err)
				}
				if err := json.Unmarshal(answer.Notice, &notice); err != nil {
					t.Fatal(err)
				}
				if answer.Issue != "LEGION" || notice.Reason != "Review the next admission batch" {
					t.Fatalf("read notice: got issue %q and reason %q", answer.Issue, notice.Reason)
				}
				testgolden.Check(t, filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-api", "controller-notice.json"),
					answer, *updateStateFixtures, "go test ./internal/daemon -run ControllerNoticeReadReturnsOnly -update")
			} else {
				var failure api.Failure
				if err := json.Unmarshal(response.Body.Bytes(), &failure); err != nil {
					t.Fatal(err)
				}
				if failure.Code != "NOTICE_NOT_FOUND" {
					t.Fatalf("read notice: got refusal %q", failure.Code)
				}
			}
		})
	}
}
