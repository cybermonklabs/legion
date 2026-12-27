package daemon

import (
	"bytes"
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
	const addressed = "Please review the priority changes."
	enqueueOutbox(t, runner.pool, runner.records, mustOutboxRow(t, "LEGION-6",
		record.RoleMessage{Role: legionController, Body: addressed}, clock))
	notice("CIVIC-1", record.ControllerNotice{Kind: "todo"})
	if rows := outboxRowsOfKindAnywhere(t, runner.pool, record.OutboxKindControllerNotice); rows != 9 {
		t.Fatalf("seeded %d controller rows, want all eight late notices and the foreign notice", rows)
	}
	var foreign int64
	if err := runner.pool.QueryRow(ctx, `select id from outbox where project = 'CIVIC' and payload->>'kind' = 'todo'`).Scan(&foreign); err != nil {
		t.Fatalf("find CIVIC's queued notice: %v", err)
	}

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	published := listener.publishes()
	if len(published) != 1 || published[0].Topic != controllerRoleTopic || published[0].Message != addressed ||
		!slices.Equal(listener.attemptedTopics(), []string{controllerRoleTopic}) {
		t.Errorf("the controller received %+v, want only the explicitly addressed message", published)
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

func TestControllerNoticeReadReturnsOnlyTheDaemonsOwnProjectNotice(t *testing.T) {
	t.Parallel()
	clock := time.Now().UTC()
	pool := isolatedOutboxPool(t)
	const key = "legion-outbox:1:1796011200000000"
	seedHistoricalControllerReadback(t, pool, 1, key, clock)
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

func seedHistoricalControllerReadback(t *testing.T, pool *store.Pool, id int64, key string, at time.Time) {
	t.Helper()
	const payload = `{"kind":"agent-question","role":"tester","class":"wake","origin":"daemon","reason":"not_answered",
		"question":{"id":"q-legacy","ref":"dispatch://LEGION-1/message/legacy-question","text":"Did the review start?",
		"asker":"user:operator","issue":"LEGION-1","session":"ses_tester"}}`
	if _, err := pool.Exec(t.Context(), `insert into published_controller_notices (id, project, issue, payload, published_at)
		values ($1, 'LEGION', 'LEGION-1', $2::jsonb || jsonb_build_object('key', $3::text), $4)`, id, payload, key, at); err != nil {
		t.Fatalf("seed a notice published by an earlier daemon: %v", err)
	}
}
