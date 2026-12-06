package daemon

//ci:reads packages/contracts/fixtures/daemon-notice/* the published controller notice goldens (testgolden.CheckText, paths from daemonNoticeFixture)
//ci:reads packages/contracts/fixtures/daemon-api/controller-notice.json the published controller notice read-back answer

import (
	"bytes"
	"context"
	"encoding/json"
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
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

// daemonNoticeFixture is the path of a published controller notice golden from this package's
// directory: packages/contracts/fixtures/daemon-notice, which pi-envoy's tests read, so the
// controller's inbound filter and the daemon check one text.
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
		records: record.NewStore(), notices: notify.New(server.URL, ""), project: "legion", now: now}
	return runner, listener
}

// alertLines are the alert lines among the JSON log entries of logged.
func alertLines(t *testing.T, logged *bytes.Buffer) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logged.String(), alertline.Message), func(entry map[string]any) bool {
		return entry["msg"] != alertline.Message
	})
}

func TestAlertLinesMatchOnlyTheAlertMessage(t *testing.T) {
	t.Parallel()
	logged := bytes.NewBufferString("{\"msg\":\"legion alert\"}\n{\"msg\":\"legion alert topic refused\"}\n")
	if lines := alertLines(t, logged); len(lines) != 1 || lines[0]["msg"] != alertline.Message {
		t.Fatalf("alert lines = %v, want only the exact alert message", lines)
	}
}

// A controller notice is published with `"origin": "daemon"` and its class at the payload's top
// level, so the controller can distinguish a wake from an architect's escalation, and from an
// alert, which the daemon publishes to the controller only while its alert route has no topic.
// The listener stamps every delivery `agent` because none names a source session.
// The mark is added at the publish, so the stored row carries neither key and a row an earlier
// release queued is marked too. The published texts are the goldens pi-envoy's tests read.
//
// The control is the code before this change, whose payload is the notice alone: the test stops
// at the missing keys.
func TestAControllerNoticeIsPublishedWithTheDaemonsOriginAndItsClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		golden, issue string
		notice        record.ControllerNotice
		class         string
	}{
		{"controller-wake.json", "LEGION", record.ControllerNotice{Kind: record.TickNotice}, "wake"},
		{"controller-escalation.json", "LEGION-2", record.ControllerNotice{Kind: "held", Phase: phase.Implementing,
			Reason: string(record.HoldEscalated), Escalation: "the plan needs a person's decision on the storage choice"}, "escalation"},
		{"controller-architect-escalation.json", "LEGION-3", record.ControllerNotice{Kind: record.ArchitectEscalationNotice,
			Role: claim.RoleArchitect, Reason: "stop the implementer of LEGION-4: it rewrites the schema the spec keeps"}, "escalation"},
		{"controller-alert.json", "LEGION-208", record.ControllerNotice{Kind: record.ClaimWriteRefusedNotice,
			Role: claim.RoleImplementer, Reason: "the store refused the write of the implementer's claim"}, "alert"},
	} {
		t.Run(tc.golden, func(t *testing.T) {
			t.Parallel()
			clock := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, tc.issue, tc.notice, clock))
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
}

// While the daemon's alert route has no topic, a controller notice of an alert kind goes to the
// controller, as a daemon of an earlier release sent it: the alert line alone would reach no
// person. It is published on the controller's role topic with the daemon's mark and class
// `alert`, and recorded for the controller's read-back, which is what the controller's plugin
// shows. A publish the listener does not take (a holder that lapsed between the role's read and
// the publish) finishes no row, so the next attempt publishes it; that first run is the control
// that a failed publish is not counted as delivered. No alert line is written.
func TestAnAlertGoesToTheControllerWhileTheAlertRouteHasNoTopic(t *testing.T) {
	t.Parallel()
	for _, notice := range alertKinds {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			clock := time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, clock))
			id := noticeRowID(t, runner.pool)

			listener.lapseAtPublish(notify.StateUnresponsive)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if attempted, taken := listener.attemptedTopics(), listener.publishes(); len(attempted) != 1 || len(taken) != 0 {
				t.Fatalf("attempted %v and the listener took %+v, want one attempt it did not take", attempted, taken)
			}
			if rows := outboxRows(t, runner.pool); rows != 1 {
				t.Fatalf("%d outbox rows after a publish the listener did not take, want the row kept for its retry", rows)
			}

			listener.lapseAtPublish("")
			clock = clock.Add(2 * time.Hour)
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox again: %v", err)
			}
			published := listener.publishes()
			if len(published) != 1 || published[0].Topic != controllerRoleTopic || published[0].Payload == nil {
				t.Fatalf("published %+v, want the notice once on %s", published, controllerRoleTopic)
			}
			var payload map[string]any
			if err := json.Unmarshal([]byte(*published[0].Payload), &payload); err != nil {
				t.Fatalf("decode the published payload: %v", err)
			}
			if payload["origin"] != "daemon" || payload["class"] != string(record.ClassAlert) ||
				payload["kind"] != string(notice.Kind) || payload["reason"] != notice.Reason {
				t.Fatalf("published the payload %v, want the %s notice marked by the daemon with class alert", payload, notice.Kind)
			}
			kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, clock)
			var read map[string]any
			if err != nil || !found || json.Unmarshal(kept.Payload, &read) != nil || read["class"] != string(record.ClassAlert) ||
				read["kind"] != string(notice.Kind) {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want the published notice", id, kept.Payload, found, err)
			}
			if lines := alertLines(t, &logged); len(lines) != 0 {
				t.Fatalf("logged the alert lines %v, want none: the controller is told the alert", lines)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows once the controller was told, want none", rows)
			}
		})
	}
}

// Once the daemon's alert route has a topic, a controller notice of an alert kind goes to that
// topic and never to the controller: nothing is published on any listener topic, and nothing is
// recorded for the controller's read-back, so a hint naming the row's key, which any session can
// write, reads back no notice and the controller's plugin shows none. The alert line names the
// project, the kind, the issue and the role, and carries the reason whole; the row finishes. The
// control is the same row with no topic (TestAnAlertGoesToTheControllerWhileTheAlertRouteHasNoTopic),
// which is published and recorded.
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
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the outbox: %v", err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Fatalf("published to %v, want an alert to reach no controller", got)
			}
			if _, messages := topic.state(); len(messages) != 1 || messages[0]["summary"] == "" {
				t.Fatalf("the alert topic took %v, want the alert once", messages)
			}
			if kept, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, time.Now()); err != nil || found {
				t.Fatalf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			lines := alertLines(t, &logged)
			if len(lines) != 1 {
				t.Fatalf("logged the alert lines %v, want one", lines)
			}
			want := map[string]any{"level": "WARN", "project": "LEGION", "kind": string(notice.Kind), "issue": "LEGION-208"}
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
		})
	}
}

// The project's watched workflows go to one side by the alert route's topic: to the controller
// while the route has none, and to the daemon's GitHub intake once it has one, never to both and,
// for a project that names some, never to neither.
func TestWatchedWorkflowsGoToTheControllerOrTheAlertTopic(t *testing.T) {
	t.Parallel()
	watched := []config.WatchedWorkflow{{Repository: ghrepo.MustParse("acme/widgets"), File: "x.yaml", Events: []string{"schedule"}}}
	controller, alerted := watchedWorkflowsFor(watched, "")
	if !reflect.DeepEqual(controller, watched) || alerted != nil {
		t.Fatalf("with no alert topic the controller follows %v and the intake alerts on %v, want the controller to follow all of them", controller, alerted)
	}
	controller, alerted = watchedWorkflowsFor(watched, "projects/scratch-project/topics/alerts-to-slack")
	if controller != nil || !reflect.DeepEqual(alerted, watched) {
		t.Fatalf("with an alert topic the controller follows %v and the intake alerts on %v, want the intake to alert on all of them", controller, alerted)
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	const reason = "Review the next admission batch"
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION",
		record.ControllerNotice{Kind: record.TickNotice, Reason: reason}, clock))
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
				if answer.Issue != "LEGION" || notice.Reason != reason {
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
