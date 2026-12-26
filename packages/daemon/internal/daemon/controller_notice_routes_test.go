package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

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

func historicalControllerQuestion(issue string) record.ControllerNotice {
	return record.ControllerNotice{
		Kind: record.AgentQuestionNotice, Role: claim.RoleTester, Reason: "not_answered",
		Question: &record.AgentQuestion{ID: "q-legacy", Issue: issue, Session: "ses_tester",
			Asker: "user:operator", Ref: "dispatch://" + issue + "/message/legacy-question", Text: "Did the review start?"},
	}
}

func TestTheOutboxFinishesLateBoardWakesWithoutPublishingThem(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := time.Now().UTC()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	notice := func(issue string, payload record.ControllerNotice) {
		t.Helper()
		row := mustOutboxRow(t, issue, payload, clock)
		enqueueOutbox(t, runner.pool, runner.records, row)
	}
	notice("LEGION", record.ControllerNotice{Kind: "tick"})
	notice("LEGION-1", record.ControllerNotice{Kind: "triage"})
	notice("LEGION-2", record.ControllerNotice{Kind: "todo"})
	notice("LEGION-3", record.ControllerNotice{Kind: "slot-free"})
	pause := record.ProjectPause{ID: 7, By: record.PauseActor{Kind: record.PauseByOperator}, At: clock}
	resume := pause
	pause.Reason = "operator paused work"
	notice("LEGION", record.ControllerNotice{Kind: "project-paused", Pause: &pause})
	notice("LEGION", record.ControllerNotice{Kind: "project-resumed", Pause: &resume})
	notice("LEGION-4", record.ControllerNotice{Kind: "tree-stalled", Reason: "the tree has not moved"})
	notice("LEGION-5", record.ControllerNotice{Kind: "worker-died", Role: claim.RoleArchitect})
	notice("LEGION-6", historicalControllerQuestion("LEGION-6"))
	notice("CIVIC-1", record.ControllerNotice{Kind: "todo"})
	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 10 {
		t.Fatalf("seeded %d controller rows, want all eight late notices and two controls", rows)
	}
	var foreign int64
	if err := runner.pool.QueryRow(ctx, `select id from outbox where project = 'CIVIC' and payload->>'kind' = 'todo'`).Scan(&foreign); err != nil {
		t.Fatalf("find CIVIC's queued notice: %v", err)
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, published := range listener.publishes() {
		if published.Topic != controllerRoleTopic || published.Payload == nil {
			t.Fatalf("unexpected controller delivery %+v", published)
		}
		var payload struct{ Kind string }
		if err := json.Unmarshal([]byte(*published.Payload), &payload); err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, payload.Kind)
	}
	if !slices.Equal(kinds, []string{"agent-question"}) {
		t.Errorf("the live controller received %q, want only the historical question", kinds)
	}
	if warnings := loggedMessages(t, logged.String(), retiredNoticeDropped); len(warnings) != 0 {
		t.Errorf("sender warned about %v, want the board copies retired silently", warnings)
	}
	var remaining int64
	if err := runner.pool.QueryRow(ctx, `select id from outbox`).Scan(&remaining); err != nil {
		t.Fatalf("find CIVIC's remaining row: %v", err)
	}
	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 1 || remaining != foreign {
		t.Errorf("remaining controller rows = %d, first id = %d, want only CIVIC row %d", rows, remaining, foreign)
	}
}

func TestTheOutboxFinishesLateBoardWakesDuringProjectRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	clock := time.Now().UTC()
	var logged bytes.Buffer
	runner, listener := routedOutbox(t, &logged, func() time.Time { return clock })
	runner.release = releasedMark(t)

	queue := func(issue, payload string) int64 {
		t.Helper()
		var id int64
		if err := runner.pool.QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', $1, $2::jsonb, 0, $3, '') returning id`,
			issue, payload, clock).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const legacy = `{"kind":"todo","legacyBoardWake":true}`
	if _, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindControllerNotice, Payload: []byte(legacy)}); err == nil || !strings.Contains(err.Error(), `unknown field "legacyBoardWake"`) {
		t.Fatalf("strict board-wake decode returned %v; want rejection of the legacy field", err)
	}
	valid := queue("LEGION-2804", `{"kind":"todo"}`)
	obsolete := queue("LEGION-2805", legacy)
	nonBoard := queue("LEGION-2806", `{"kind":"workspace-kept","reason":"the operator kept this workspace"}`)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	queuedReason := func(id int64) *string {
		t.Helper()
		var reason *string
		if err := runner.pool.QueryRow(ctx, `select (select last_error from outbox where id = $1)`, id).Scan(&reason); err != nil {
			t.Fatal(err)
		}
		return reason
	}
	for _, id := range []int64{valid, obsolete} {
		if reason := queuedReason(id); reason != nil {
			t.Errorf("retired controller row %d did not finish during release: %s", id, *reason)
		}
	}
	if reason := queuedReason(nonBoard); reason == nil {
		t.Error("the non-board workspace copy was removed during release")
	} else if !strings.Contains(*reason, errProjectReleased.Error()) {
		t.Errorf("non-board workspace copy last error = %q, want a project-release hold", *reason)
	}
	if attempts := listener.attemptedTopics(); len(attempts) != 0 {
		t.Errorf("attempted controller publications during release: %v", attempts)
	}
}
func TestAControllerNoticeIsPublishedWithTheDaemonsOriginAndItsClass(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		golden, issue string
		notice        record.ControllerNotice
		class         string
	}{
		{"controller-wake.json", "LEGION-1", historicalControllerQuestion("LEGION-1"), "wake"},
		{"controller-escalation.json", "LEGION-2", record.ControllerNotice{Kind: "held", Phase: phase.Implementing,
			Reason: string(record.HoldEscalated), Escalation: "the plan needs a person's decision on the storage choice"}, "escalation"},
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
			testgolden.CheckText(t, daemonNoticeFixture(tc.golden), []byte(text+"\n"), *updateStateFixtures, daemonNoticeRewrite)
		})
	}
}

func TestARetiredAlertKindReachesNoController(t *testing.T) {
	t.Parallel()
	for _, notice := range []record.ControllerNotice{
		{Kind: record.ClaimWriteRefusedNotice, Role: claim.RoleImplementer, Reason: "the store refused the implementer's claim write"},
		{Kind: "session-store-fault", Role: claim.RoleImplementer, Phase: phase.Implementing, Reason: "the session store could not be read"},
		{Kind: "worker-stalled", Role: claim.RoleArchitect, Reason: "the worker did not stop"},
		{Kind: record.CoreObligationAlertNotice, Reason: "the step is still open",
			Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-208/default/2/implementer/1", Episode: 1}},
		{Kind: record.StallStoppedNotice, Role: claim.RoleArchitect, Reason: "the architect's stalled tool call could not be recovered"},
	} {
		t.Run(string(notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
			enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-208", notice, time.Now()))
			id := noticeRowID(t, runner.pool)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if got := listener.attemptedTopics(); len(got) != 0 {
				t.Errorf("published to %v, want no send to the controller", got)
			}
			if kept, found, err := store.PublishedControllerNotice(t.Context(), runner.pool, "LEGION", id, "", time.Now()); err != nil || found {
				t.Errorf("the read-back of row %d = %s, %t, %v; want no notice recorded for the controller", id, kept.Payload, found, err)
			}
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Errorf("outbox holds %d rows; want the retired row settled", rows)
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
		{"LEGION-1", historicalControllerQuestion("LEGION-1"), record.ClassWake},
		{"LEGION-2", record.ControllerNotice{Kind: "held", Phase: phase.Implementing, Reason: string(record.HoldEscalated),
			Escalation: "the plan needs a person's decision on the storage choice"}, record.ClassEscalation},
	} {
		t.Run(string(tc.notice.Kind), func(t *testing.T) {
			t.Parallel()
			var logged bytes.Buffer
			runner, listener := routedOutbox(t, &logged, time.Now)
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
			if rows := outboxRows(t, runner.pool); rows != 0 {
				t.Fatalf("%d outbox rows once the controller was told, want none", rows)
			}
		})
	}
}

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return clock })
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-1",
		historicalControllerQuestion("LEGION-1"), time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC)))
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
				if answer.Issue != "LEGION-1" || notice.Reason != "not_answered" || notice.Question == nil || notice.Question.ID != "q-legacy" {
					t.Fatalf("read notice: got issue %q and notice %+v, want the historical question for LEGION-1", answer.Issue, notice)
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
