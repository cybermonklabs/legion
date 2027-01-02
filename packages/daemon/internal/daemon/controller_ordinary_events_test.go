package daemon

import (
	"context"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheControllerTakesNoNoticeOfAnOrdinaryEventAndEachOperationalNoticeOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	listener := newControllerRoleListener()
	listener.answer("ses_controller", notify.StateLive)
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	clock := time.Now().UTC()

	ordinary := map[string]string{
		"held":                       `{"kind":"held","role":"planner","phase":"planning"}`,
		"pod-wait-held":              `{"kind":"pod-wait-held","role":"implementer","reason":"The pods of the project wait while the cluster has no room."}`,
		"update-stalled":             `{"kind":"update-stalled","role":"implementer","reason":"The update round of the release waits past its bound."}`,
		"project-paused":             `{"kind":"project-paused","reason":"the model provider is down"}`,
		"project-resumed":            `{"kind":"project-resumed"}`,
		"todo":                       `{"kind":"todo"}`,
		"slot-free":                  `{"kind":"slot-free"}`,
		"triage":                     `{"kind":"triage"}`,
		"parked-decision":            `{"kind":"parked-decision"}`,
		"intake-gave-up":             `{"kind":"intake-gave-up"}`,
		"memory-guard-kill":          `{"kind":"memory-guard-kill","reason":"The memory guard ended a program of the controller's pod."}`,
		"production-check-held":      `{"kind":"production-check-held"}`,
		"core-obligation-controller": `{"kind":"core-obligation-controller","reason":"a refusal","obligation":{"kind":"step","subject":"s","episode":1}}`,
		"tree-stalled":               `{"kind":"tree-stalled","reason":"LEGION-1 has stopped."}`,
	}
	for kind, payload := range ordinary {
		if _, err := pool.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('controller_notice', 'LEGION-1', $1::jsonb, 0, $2, '')`, payload, clock.Add(-time.Minute)); err != nil {
			t.Fatalf("queue the %s notice an earlier release wrote for the controller: %v", kind, err)
		}
	}
	rootArchitect := mustOutboxRow(t, "LEGION-2", record.ControllerNotice{Kind: "worker-died", Role: claim.RoleArchitect,
		Reason: "The architect of LEGION-2 cannot start: its last start failed."}, clock)
	unsaved := mustOutboxRow(t, "LEGION-3", record.ControllerNotice{Kind: "conversations-unsaved",
		Reason: "The conversations of 6 agents of this project are not saved outside their pods."}, clock)
	enqueueOutbox(t, pool, records, rootArchitect)
	enqueueOutbox(t, pool, records, unsaved)

	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records,
		notices: notify.New(server.URL, ""), project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	var rootArchitects, unsavedConversations, others []string
	for _, p := range listener.publishes() {
		if p.Topic != controllerRoleTopic {
			t.Fatalf("published %q to %s, want every controller notice on %s", p.Message, p.Topic, controllerRoleTopic)
		}
		switch p.Message {
		case "worker-died on LEGION-2":
			rootArchitects = append(rootArchitects, p.Message)
		case "conversations-unsaved on LEGION-3":
			unsavedConversations = append(unsavedConversations, p.Message)
		default:
			others = append(others, p.Message)
		}
	}
	slices.Sort(others)
	if len(others) != 0 {
		t.Errorf("the controller's role topic took %q, want no message of an ordinary event", others)
	}
	if len(rootArchitects) != 1 {
		t.Errorf("the controller's role topic took %d notices that the root architect of LEGION-2 cannot start, want one", len(rootArchitects))
	}
	if len(unsavedConversations) != 1 {
		t.Errorf("the controller's role topic took %d notices that the conversations of the project are not saved, want one", len(unsavedConversations))
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Errorf("%d outbox rows after the run, want none: each ordinary event's notice is settled unsent and waits for no retry", rows)
	}
}
