package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

// daemonNoticeFixture is the path of a published controller notice golden from this package's
// directory: packages/contracts/fixtures/daemon-notice, which pi-envoy's tests read, so the
// controller's plugin and the daemon check one text.
func daemonNoticeFixture(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-notice", name)
}

// daemonNoticeRewrite is the command that writes the published controller notice goldens again.
const daemonNoticeRewrite = "LEGION_TEST_PG_DSN=... go test ./internal/daemon/ -run 'AControllerNoticeIsPublishedWith' -update"

// routedOutbox is an outbox over a store with a registered controller whose session holds the
// controller's role live, so a notice that goes to the controller is published, and whose log is
// written to logged as JSON.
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

func TestAPendingBoardWakeFromAnOlderBuildIsFinishedUnsent(t *testing.T) {
	t.Parallel()
	for _, kind := range []record.NoticeKind{
		record.TickNotice, record.TriageNotice, record.TodoNotice, record.SlotFreeNotice,
		record.ProjectPausedNotice, record.ProjectResumedNotice, "worker-died",
	} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			now := time.Now().UTC()
			runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
			notice := record.ControllerNotice{Kind: kind}
			if kind == "worker-died" {
				notice.Role, notice.Reason = claim.RoleArchitect, "the root process ended"
			}
			if kind == record.ProjectPausedNotice || kind == record.ProjectResumedNotice {
				notice.Pause = &record.ProjectPause{ID: 1, By: record.PauseActor{Kind: record.PauseByOperator}, At: now.Add(-time.Minute)}
				if kind == record.ProjectPausedNotice {
					notice.Pause.Reason = "maintenance"
				}
			}
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1", notice, now.Add(-time.Minute)))
			retiredID := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.publishes(); len(got) != 0 {
				t.Errorf("sent retired notice %s to the controller: %+v", kind, got)
			}
			if got := outboxRows(t, runner.pool); got != 0 {
				t.Errorf("outbox has %d rows after settling retired row %d, want none", got, retiredID)
			}
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1",
				record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, now.Add(-time.Second)))
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.publishes(); len(got) != 1 || got[0].Topic != controllerRoleTopic {
				t.Errorf("published %+v, want only the retained tree-stalled route", got)
			}
		})
	}
}

func TestADeadLetterSettlesOnlyItsExactRetiredControllerNotice(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	for _, seed := range []struct {
		id            int64
		project, kind string
	}{
		{27, "LEGION", "tick"},
		{28, "OTHER", "tick"},
		{29, "LEGION", "tree-stalled"},
	} {
		payload, err := json.Marshal(map[string]string{"kind": seed.kind, "key": record.OutboxPublishKey(seed.id, now)})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.RetainControllerNotice(ctx, pool, seed.project, seed.id, seed.project+"-1", payload, now); err != nil {
			t.Fatal(err)
		}
	}
	var logged bytes.Buffer
	handler := controllerNoticeDeadLetters{project: "LEGION", log: slog.New(slog.NewJSONHandler(&logged, nil)), records: record.NewStore()}
	key := record.OutboxPublishKey(27, now)
	for _, letter := range []struct{ id, key string }{
		{"wrong-time", record.OutboxPublishKey(27, now.Add(time.Microsecond))},
		{"foreign-project", record.OutboxPublishKey(28, now)},
		{"still-active", record.OutboxPublishKey(29, now)},
		{"retired", key},
		{"retired", key},
	} {
		if _, err := intake.ApplyFact(ctx, pool, "envoy", letter.id, intake.ControllerNoticeDeadLetter{Key: letter.key}, handler); err != nil {
			t.Fatalf("apply %s: %v", letter.id, err)
		}
	}
	lines := loggedMessages(t, logged.String(), "controller delivery report matched a retired notice")
	if len(lines) != 1 || lines[0]["key"] != key || lines[0]["issue"] != "LEGION-1" || lines[0]["kind"] != "tick" {
		t.Fatalf("settlements = %+v, want one for LEGION-1's old tick under %s", lines, key)
	}
}

func TestAPendingClosedCheckNoticeBecomesItsAsk(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return now })
	const issue = "LEGION-1"
	at := now.Add(-time.Minute)
	for _, result := range []string{"result-9", "result-10"} {
		notice := record.ControllerNotice{Kind: record.ClosedCheckFailedNotice, Reason: issue +
			" closed on its checks, and check c-done then recorded a fail: result " + result +
			". Legion opens and reopens nothing for it. Route the fail as you route any defect."}
		id := runOldAskControllerCopy(t, runner, issue, notice, at)
		var ask record.PersonAsk
		err := runner.pool.QueryRow(t.Context(), `select payload from outbox
			where issue = $1 and kind = 'person_ask' and payload->>'episode' = $2`,
			issue, "closed-check-failed:"+result).Scan(&ask)
		if err != nil || !strings.Contains(ask.Question, result) || !strings.Contains(ask.Question, "c-done") ||
			!slices.Equal(ask.Options, []string{"Fix it in a new issue", "Not a defect"}) {
			t.Errorf("converted ask = %+v, %v; want the closed check and options for %s", ask, err, result)
		}
		key := retainFaultCopy(t, runner, id, issue, notice, at, now)
		applyFaultCopyDeadLetter(t, runner, result, key)
	}
	const sentResult = "result-without-check"
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		// The previous daemon has already delivered the ask and kept its receipt.
		_, err := runner.records.MarkProcessed(ctx, tx, "person_ask", issue+":closed-check-failed:"+sentResult)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	notice := record.ControllerNotice{Kind: record.ClosedCheckFailedNotice, Reason: issue +
		" closed on its checks, and check  then recorded a fail: result " + sentResult +
		". Legion opens and reopens nothing for it. Route the fail as you route any defect."}
	id := runOldAskControllerCopy(t, runner, issue, notice, at)
	applyFaultCopyDeadLetter(t, runner, sentResult, retainFaultCopy(t, runner, id, issue, notice, at, now))
	if got := loggedMessages(t, logged.String(), "controller delivery report matched a retired notice"); len(got) != 3 {
		t.Errorf("matched delivery reports = %v, want all three historical publications matched", got)
	}
	if got := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindPersonAsk); got != 2 {
		t.Errorf("queued %d asks; want two new results and no second ask for the already delivered result", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("closed check attempted controller delivery: %v", got)
	}
}

func TestPendingMergeUnreadBecomesOneAskForItsStandingRead(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	issue := retroRunningTree()
	issue.Phase, issue.Status, issue.DispatchStatus = phase.Done, "done", "done"
	putOutboxIssue(t, runner.pool, runner.records, issue)
	read := record.MergeRead{Issue: issue.Key, Generation: 1, Requester: record.RequesterPerson, Request: "Repair the build",
		Progress: record.MergeReadProgress{Stage: record.MergeReadStageLinks, State: record.MergeReadStateUnread, Resolved: issue.Repo}}
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue.Key, read, now.Add(-time.Hour)))
	var readID int64
	if err := runner.pool.QueryRow(t.Context(), `select id from outbox where issue = $1 and kind = 'merge_read'`, issue.Key).Scan(&readID); err != nil {
		t.Fatal(err)
	}
	notice := record.ControllerNotice{Kind: record.MergeUnreadNotice, Reason: "Legion cannot tell whether the work merged"}
	for range 2 {
		runOldAskControllerCopy(t, runner, issue.Key, notice, now.Add(-time.Minute))
	}
	var ask record.PersonAsk
	err := runner.pool.QueryRow(t.Context(), `select payload from outbox where issue = $1 and kind = 'person_ask'`, issue.Key).Scan(&ask)
	if err != nil || ask.Episode != fmt.Sprintf("merge-unread:%d", readID) || !strings.Contains(ask.Question, read.Request) {
		t.Fatalf("merge read ask = %+v, %v; want its standing request and read ID %d", ask, err, readID)
	}
	if got := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindPersonAsk); got != 1 {
		t.Fatalf("queued %d asks from two copies of one unread merge, want one", got)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Fatalf("unread merge attempted controller delivery: %v", got)
	}
}

// Run just the historical row, leaving any person ask or standing merge read for the test to inspect.
func runOldAskControllerCopy(t *testing.T, runner *outbox, issue string, notice record.ControllerNotice, at time.Time) int64 {
	t.Helper()
	id := enqueueFaultCopy(t, runner, issue, notice, at, at)
	if err := runner.runRow(t.Context(), record.OutboxRow{ID: id, Issue: issue, Kind: record.OutboxKindControllerNotice}); err != nil {
		t.Fatal(err)
	}
	var pending bool
	if err := runner.pool.QueryRow(t.Context(), `select exists (select 1 from outbox where id = $1)`, id).Scan(&pending); err != nil || pending {
		t.Fatalf("old %s row %d still pending = %t, error %v; want it finished", notice.Kind, id, pending, err)
	}
	return id
}

// alertLines are the alert lines among the JSON log entries of logged.
func alertLines(t *testing.T, logged *bytes.Buffer) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logged.String(), alertline.Message), func(entry map[string]any) bool {
		return entry["msg"] != alertline.Message
	})
}

// The remaining wake carries its origin and class even when its row predates those fields.
func TestAControllerNoticeIsPublishedWithTheDaemonsOriginAndItsClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		golden, issue string
		notice        record.ControllerNotice
		class         string
	}{
		{"controller-wake.json", "LEGION-1", record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, "wake"},
	} {
		t.Run(tc.golden, func(t *testing.T) {
			t.Parallel()
			clock := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, tc.issue, tc.notice, clock))
			var stored string
			if err := runner.pool.QueryRow(context.Background(), "select payload::text from outbox where kind = 'controller_notice'").Scan(&stored); err != nil {
				t.Fatalf("read the stored row: %v", err)
			}
			if strings.Contains(stored, "origin") || strings.Contains(stored, `"class"`) {
				t.Fatalf("the stored row carries the mark, %s; want it added at the publish alone", stored)
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			published := listener.publishes()
			if len(published) != 1 || published[0].Payload == nil {
				t.Fatalf("published %+v, want the notice once, with a payload", published)
			}
			text := *published[0].Payload
			var payload map[string]any
			if err := json.Unmarshal([]byte(text), &payload); err != nil {
				t.Fatalf("decode the published payload %q: %v", text, err)
			}
			if payload["origin"] != "daemon" || payload["class"] != tc.class || payload["kind"] != string(tc.notice.Kind) ||
				payload["key"] != published[0].DedupeKey {
				t.Fatalf("published the payload %s, want kind %s with origin daemon and class %s", text, tc.notice.Kind, tc.class)
			}
			if lines := alertLines(t, &logged); len(lines) != 0 {
				t.Fatalf("logged the alert lines %v for a %s, want none: only an alert is one", lines, tc.class)
			}
			testgolden.CheckText(t, daemonNoticeFixture(tc.golden), []byte(text+"\n"), *updateStateFixtures, daemonNoticeRewrite)
		})
	}
}

// alertKinds are a controller notice of each alert kind (record.ClassAlert), as its row carries it.
var alertKinds = []record.ControllerNotice{
	{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer, Reason: "the store refused the write of the implementer's claim"},
	{Kind: "session-store-fault", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "the session store could not be asked"},
	{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "silent 3,600 s past its bound; the stop was not confirmed"},
	{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: "the architect of LEGION-208 has a `bash` call that its stall watch cannot recover from on its own"},
	{Kind: record.CoreObligationAlertNotice, Reason: "Obligation step LEGION-208/default/2/implementer/1 episode 1 remains open at its alert point; no agent carries it",
		Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}},
}

// An alert goes to its topic, never to a controller topic or the controller's read-back.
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
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, "", time.Now()); err != nil || found {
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

// A rebuilt project's controller notice of an alert kind never reaches its controller, even while
// the daemon's alert route has no topic: nothing is published on any
// listener topic and nothing is recorded for the controller's read-back, so the controller's
// plugin has no notice to show. The alert reaches no person either, and that is no success and no
// silent loss: the route writes the alert line with the reason whole and a line at ERROR, and the
// row ends refused at its first run, with the outbox's own line at ERROR that it finished
// undelivered, rather than retry on its issue's board lane, where it would hold the issue's later
// writes and the controller's wakes behind it for ever.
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
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, "", time.Now()); err != nil || found {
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

// The tree-stalled wake still reaches the controller with or without an alert topic.
func TestARebuiltProjectsControllerIsToldItsTreeStalledWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		issue  string
		notice record.ControllerNotice
		class  record.NoticeClass
	}{
		{"LEGION-1", record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, record.ClassWake},
	} {
		for _, withTopic := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, alert topic %t", tc.notice.Kind, withTopic), func(t *testing.T) {
				t.Parallel()
				var logged bytes.Buffer
				runner, listener := routedOutbox(t, &logged, time.Now)
				if withTopic {
					runner.alerts = alertRouteTo(t, &logged, &pubsubStandin{})
				} else {
					route, err := alertline.NewRoute(context.Background(), runner.log, "LEGION", "")
					if err != nil {
						t.Fatalf("NewRoute with no topic: %v", err)
					}
					runner.alerts = route
				}
				enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, tc.issue, tc.notice, time.Now()))
				id := noticeRowID(t, runner.pool)
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run the outbox: %v", err)
				}
				published := listener.publishes()
				if len(published) != 1 || published[0].Topic != controllerRoleTopic || published[0].Payload == nil {
					t.Fatalf("published %+v, want the %s notice once on %s", published, tc.notice.Kind, controllerRoleTopic)
				}
				var payload map[string]any
				if err := json.Unmarshal([]byte(*published[0].Payload), &payload); err != nil {
					t.Fatalf("decode the published payload: %v", err)
				}
				if payload["origin"] != "daemon" || payload["class"] != string(tc.class) || payload["kind"] != string(tc.notice.Kind) {
					t.Fatalf("published the payload %v, want the %s notice marked by the daemon with class %s", payload, tc.notice.Kind, tc.class)
				}
				if _, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, published[0].DedupeKey, time.Now()); err != nil || !found {
					t.Fatalf("the read-back of row %d is found %t, %v; want the published notice recorded", id, found, err)
				}
				if lines := alertLines(t, &logged); len(lines) != 0 {
					t.Fatalf("logged the alert lines %v for a %s, want none", lines, tc.class)
				}
				if rows := outboxRows(t, runner.pool); rows != 0 {
					t.Fatalf("%d outbox rows once the controller was told, want none", rows)
				}
			})
		}
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	const reason = "the tree has not moved"
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1",
		record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: reason}, time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	if len(published) != 1 {
		t.Fatalf("outbox published %d notices, want one", len(published))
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
				Pool: runner.pool, Project: strings.ToLower(tc.project), DispatchProject: tc.project,
				Grants: grants, Now: func() time.Time { return tc.at },
			}).Handler
			body, err := json.Marshal(api.ControllerNoticeRequest{GrantID: grant.ID, Key: published[0].DedupeKey})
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
				if answer.Issue != "LEGION-1" || notice.Reason != reason {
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
