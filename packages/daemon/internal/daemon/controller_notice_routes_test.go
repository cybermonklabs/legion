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

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

func daemonNoticeFixture(name string) string {
	return filepath.Join("..", "..", "..", "contracts", "fixtures", "daemon-notice", name)
}

const daemonNoticeRewrite = "LEGION_TEST_PG_DSN=... go test ./internal/daemon/ -run 'AControllerNoticeIsPublishedWith' -update"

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

func TestAnExplicitControllerNoticeSurvivesVacancyPastTheOrdinaryKeep(t *testing.T) {
	t.Parallel()
	controllerNoticeSurvivesVacancy(t, record.ArchitectEscalationNotice, "")
}

func TestATriageNoticeWaitsThroughControllerVacancyBeforeItsFirstPublish(t *testing.T) {
	t.Parallel()
	controllerNoticeSurvivesVacancy(t, record.TriageNotice, "")
}

func TestASavedTriageNoticeStillWaitsForItsFirstPublish(t *testing.T) {
	t.Parallel()
	controllerNoticeSurvivesVacancy(t, record.TriageNotice, "saved")
}

func TestALegacySavedTriageNoticeStillWaitsForItsFirstPublish(t *testing.T) {
	t.Parallel()
	controllerNoticeSurvivesVacancy(t, record.TriageNotice, "legacy")
}

func controllerNoticeSurvivesVacancy(t *testing.T, kind record.NoticeKind, frame string) {
	t.Helper()
	const issue = "LEGION-208"
	const reason = "Only for the controller that takes the vacant role."
	var logged bytes.Buffer
	clock := time.Now().UTC().Truncate(time.Second)
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	board := &postingDispatch{t: t}
	runner.dispatch = board
	listener.answer("", "")
	ctx := t.Context()
	drain := func() {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the notice outbox: %v", err)
		}
	}

	payload := record.ControllerNotice{Kind: kind, Role: claim.RoleArchitect, Reason: reason}
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue, payload, clock))
	row := noticeRowID(t, runner.pool)
	key := rowKey(t, runner.pool, row)
	if frame != "" {
		class, _ := record.ControllerNoticeClass(kind)
		saved := markedNotice{Notice: record.Notice(payload), Origin: noticeOrigin, Class: class, Key: key}
		message := noticeSummary(kind, issue)
		if frame == "legacy" {
			key = fmt.Sprintf("legion-outbox:%d", row)
			saved.Key = key
			encoded, err := json.Marshal(saved)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := runner.pool.Exec(ctx, `update outbox
				set first_publish = jsonb_build_object('message', $2::text, 'payload', $3::text, 'dedupe_key', $4::text)
				where id = $1`, row, message, string(encoded), key); err != nil {
				t.Fatalf("save the legacy frame before the listener was called: %v", err)
			}
		} else {
			leased := claimedRow(t, runner, row)
			if _, _, _, err := runner.firstPublish(ctx, leased, message, saved, key); err != nil {
				t.Fatalf("save the frame before the listener was called: %v", err)
			}
			if err := runner.retryAt(ctx, leased, clock, fmt.Errorf("test stopped after saving the frame")); err != nil {
				t.Fatalf("release the fixture's lease before replay: %v", err)
			}
		}
	}
	drain()
	var due time.Time
	var attempts int
	var lastError string
	if err := runner.pool.QueryRow(ctx, "select next_at, attempts, last_error from outbox where id = $1", row).
		Scan(&due, &attempts, &lastError); err != nil {
		t.Fatalf("the explicit controller row must remain queued during vacancy: %v (issue posts=%d)", err, board.postsTo(issue))
	}
	t.Logf("vacant controller: row=%d attempts=%d retry in %v, last error=%q", row, attempts, due.Sub(clock), lastError)
	if len(listener.attemptedTopics()) != 0 || board.postsTo(issue) != 0 || attempts == 0 {
		t.Fatalf("vacancy must defer the explicit message without a publish or issue post:\n%s", logged.String())
	}

	clock = clock.Add(61 * time.Minute)
	if clock.Before(due) {
		t.Fatalf("fixture did not reach the recorded retry: the row is due in %v", due.Sub(clock))
	}
	listener.answer("ses_controller", notify.StateLive)
	drain()
	published := listener.publishes()
	if len(published) != 1 {
		t.Fatalf("later controller got %d publishes after 61 simulated minutes, want one (HTTP attempts=%d, issue posts=%d, rows=%d):\n%s",
			len(published), len(listener.attemptedTopics()), board.postsTo(issue), outboxRows(t, runner.pool), logged.String())
	}
	if p := published[0]; p.Topic != controllerRoleTopic || p.DedupeKey != key || p.Payload == nil || !strings.Contains(*p.Payload, reason) {
		t.Fatalf("later controller got %+v, want the original explicit message on %s under %s", p, controllerRoleTopic, key)
	}
	if posts := board.postsTo(issue); posts != 0 {
		t.Fatalf("the explicit message was also posted on its issue %d times", posts)
	}
	if rows := outboxRows(t, runner.pool); rows != 1 {
		t.Fatalf("the listener stored the explicit message; want its one row waiting for the controller's take, got %d", rows)
	}
	reportTakingSession(t, runner, outboxPublish{topic: controllerRoleTopic, key: key}, "ses_controller")
	drain()
	if rows := outboxRows(t, runner.pool); rows != 0 || len(listener.attemptedTopics()) != 1 || board.postsTo(issue) != 0 {
		t.Fatalf("the controller's take left %d rows, %d attempts and %d issue posts; want only the original attempt",
			rows, len(listener.attemptedTopics()), board.postsTo(issue))
	}
	t.Log("the later controller took the original explicit message once, with no issue post")
}

func TestAControllerHolderReadFailureKeepsTheNoticeAndReportsAnOutage(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	var logged bytes.Buffer
	clock := time.Now().UTC().Truncate(time.Second)
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	board := &refusingNoticeBoard{postingDispatch: postingDispatch{t: t}}
	runner.dispatch = board
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, issue, record.ControllerNotice{
		Kind: record.TriageNotice, Role: claim.RoleArchitect, Reason: "A waiting controller notice.",
	}, clock))
	row := noticeRowID(t, runner.pool)
	key := rowKey(t, runner.pool, row)

	listener.answer("", "")
	runNoticeRuntime(t, runner)
	runNoticeRuntime(t, runner)
	if _, owed := outboxRowOf(t, runner.pool, row); !owed || len(board.joins) != 0 ||
		len(listener.attemptedTopics()) != 0 || board.postsTo(issue) != 0 {
		t.Fatalf("ordinary vacancy: owed=%v, joins=%+v, publish attempts=%v, comments=%d",
			owed, board.joins, listener.attemptedTopics(), board.postsTo(issue))
	}

	listener.setHolderReadUnavailable(true)
	for range 2 {
		clock = clock.Add(time.Minute)
		runNoticeRuntime(t, runner)
		runNoticeRuntime(t, runner)
	}
	if _, owed := outboxRowOf(t, runner.pool, row); !owed || len(board.joins) != 1 ||
		board.joins[0].Kind != "notice-publish" || board.joins[0].Subject != issue ||
		board.joins[0].Episode != row || len(board.ends) != 0 || len(listener.attemptedTopics()) != 0 || board.postsTo(issue) != 0 {
		t.Fatalf("holder read outage: owed=%v, joins=%+v, ends=%v, publish attempts=%v, comments=%d; want one outage for %s row %d",
			owed, board.joins, board.ends, listener.attemptedTopics(), board.postsTo(issue), issue, row)
	}

	listener.setHolderReadUnavailable(false)
	listener.answer("ses_controller", notify.StateLive)
	clock = clock.Add(61 * time.Minute)
	runNoticeRuntime(t, runner)
	runNoticeRuntime(t, runner)
	published := listener.publishes()
	if len(published) != 1 || published[0].DedupeKey != key || len(board.joins) != 1 ||
		len(board.ends) != 1 || board.ends[0] != board.joins[0].Item {
		t.Fatalf("holder read recovered: publishes=%+v, joins=%+v, ends=%v; want one publish under %s and the matching outage ended",
			published, board.joins, board.ends, key)
	}
	reportTakingSession(t, runner, outboxPublish{topic: controllerRoleTopic, key: key}, "ses_controller")
	runNoticeRuntime(t, runner)
	if left := outboxRows(t, runner.pool); left != 0 || board.postsTo(issue) != 0 {
		t.Fatalf("the controller took its notice: %d rows left and %d comments, want neither", left, board.postsTo(issue))
	}
}

func alertLines(t *testing.T, logged *bytes.Buffer) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedMessages(t, logged.String(), alertline.Message), func(entry map[string]any) bool {
		return entry["msg"] != alertline.Message
	})
}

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

var alertKinds = []record.ControllerNotice{
	{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer, Reason: "the store refused the write of the implementer's claim"},
	{Kind: "session-store-fault", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "the session store could not be asked"},
	{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "silent 3,600 s past its bound; the stop was not confirmed"},
	{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: "the architect of LEGION-208 has a `bash` call that its stall watch cannot recover from on its own"},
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

func TestQueuedObligationAlertDoesNotSendASecondCopy(t *testing.T) {
	t.Parallel()
	var log bytes.Buffer
	runner, listener := routedOutbox(t, &log, time.Now)
	output := captureNoticeOutputs(t, runner)
	const issue = "LEGION-208"
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, issue, record.ControllerNotice{
		Kind: record.CoreObligationAlertNotice, Reason: "An earlier daemon already queued the issue post.",
		Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1},
	}, time.Now()))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 || outboxRows(t, runner.pool) != 0 {
		t.Fatalf("legacy alert attempted %v or left a row; want neither", got)
	}
	output.requireCount(t, issue, 0)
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

func TestARebuiltProjectsControllerIsToldItsWakesAndEscalations(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		issue  string
		notice record.ControllerNotice
		class  record.NoticeClass
	}{
		{"LEGION", record.ControllerNotice{Kind: record.TickNotice}, record.ClassWake},
		{"LEGION-4", record.ControllerNotice{Kind: record.ArchitectStalledNotice, Role: claim.RoleArchitect,
			Reason: "the architect took nothing: LEGION-4 holds an untaken task"}, record.ClassWake},
		{"LEGION-2", record.ControllerNotice{Kind: "held", Phase: phase.Implementing, Reason: string(record.HoldEscalated),
			Escalation: "the plan needs a person's decision on the storage choice"}, record.ClassEscalation},
		{"LEGION-3", record.ControllerNotice{Kind: record.ArchitectEscalationNotice, Role: claim.RoleArchitect,
			Reason: "stop the implementer of LEGION-4: it rewrites the schema the spec keeps"}, record.ClassEscalation},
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
				if tc.notice.Reason != "" && payload["reason"] != tc.notice.Reason {
					t.Fatalf("published reason %q, want the stored reason %q", payload["reason"], tc.notice.Reason)
				}
				if _, found, err := store.PublishedControllerNotice(context.Background(), runner.pool, "LEGION", id, published[0].DedupeKey, time.Now()); err != nil || !found {
					t.Fatalf("the read-back of row %d is found %t, %v; want the published notice recorded", id, found, err)
				}
				if rows := outboxRows(t, runner.pool); rows != 1 {
					t.Fatalf("%d outbox rows after storage, want one waiting for the controller's take", rows)
				}
				takePublishedNotice(t, runner, outboxPublish{topic: published[0].Topic, key: published[0].DedupeKey}, runner.now())
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Fatalf("run the outbox after the controller's take: %v", err)
				}
				if got := listener.attemptedTopics(); !slices.Equal(got, []string{controllerRoleTopic}) {
					t.Fatalf("publish attempts after the controller's take = %v, want only the original publish to %s", got, controllerRoleTopic)
				}
				if lines := alertLines(t, &logged); len(lines) != 0 {
					t.Fatalf("logged the alert lines %v for a %s, want none", lines, tc.class)
				}
				if rows := outboxRows(t, runner.pool); rows != 0 {
					t.Fatalf("%d outbox rows after the controller's take, want none", rows)
				}
			})
		}
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	const reason = "Review the next admission batch"
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION",
		record.ControllerNotice{Kind: record.TickNotice, Reason: reason}, time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)))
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
