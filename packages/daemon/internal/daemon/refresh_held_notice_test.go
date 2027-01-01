package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/alertline"
	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestAHeldStalePluginRefreshKeepsOneNoticeForItsIssueAcrossRestart(t *testing.T) {
	t.Parallel()
	listener := newNoticeListener()
	listener.refuseUnheldRoles()
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.PostgresDSN, cfg.EnvoyURL = pool.Config().ConnString(), server.URL
	project, err := claim.ProjectToken(cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	issue, other := cfg.Project+"-1", cfg.Project+"-2"
	worker, err := claim.AgentToken(project, issue, claim.Agent("implementer-1"))
	if err != nil {
		t.Fatal(err)
	}
	owner, err := claim.NewToken(project, issue, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	otherOwner, err := claim.NewToken(project, other, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	listener.holds(string(otherOwner), "ses_other_architect")
	listener.holds(string(claim.ControllerToken(project)), "ses_controller")

	now := time.Now().UTC()
	oldContract := api.DaemonAPIVersion() - 1
	// A next task waits behind the worker's turn, so a refresh is owed, and the turn holds it.
	// Without owed work the lane moves no process, so nothing is held and no notice goes out.
	stale := supervise.Claim{
		Token: worker, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses_implementer",
		SessionFile: filepath.Join(cfg.StateDir, "implementer.jsonl"), PluginContract: oldContract,
		Locator: pluginTestLocator(worker), LastTurnStart: now, Pending: owedTask(worker),
	}
	seedWorkflowTree(t, cfg.PostgresDSN, project, record.Issue{
		Key: issue, Tree: issue, Project: cfg.Project, Repo: "acme/widgets", GitHubRepo: "acme/widgets",
		DefaultBranch: "main", Title: "Held refresh", Phase: phase.Implementing, Status: "in_progress",
		Generation: 1, HandedOver: true, Rank: "U",
	}, stale)

	logs := &syncBuffer{}
	boot := func(rt *fake.Runtime) (*daemon, *supervisor) {
		t.Helper()
		rt.InPod = true
		o := fakeRuntime(rt, &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.outboxSweep = 20 * time.Millisecond
		var sup *supervisor
		o.supervising = func(s *supervisor, _ func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			sup = s
		}
		d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
		if sup == nil {
			t.Fatal("the daemon did not attach its workflow supervisor")
		}
		return d, sup
	}
	const kind = "refresh-held"
	topic := notify.RoleTopicPrefix + string(owner)
	message := kind + " on " + issue
	refreshPublications := func(publishes []listenerPublish) []listenerPublish {
		var refreshes []listenerPublish
		for _, publish := range publishes {
			if strings.HasPrefix(publish.Message, kind) {
				refreshes = append(refreshes, publish)
			}
		}
		return refreshes
	}
	refreshRows := func() int {
		t.Helper()
		var count int
		if err := pool.QueryRow(t.Context(), `select count(*) from outbox
			where payload->>'kind' in ('refresh-held', 'refresh-held-alert')`).Scan(&count); err != nil {
			t.Fatalf("count held-refresh outbox rows: %v", err)
		}
		return count
	}

	rt := fake.NewRuntime()
	d, _ := boot(rt)
	var first listenerPublish
	testwait.Eventually(t, "the held refresh's first publish to its vacant architect", func() bool {
		refused := refreshPublications(listener.refusedOn(topic))
		if len(refused) == 0 {
			return false
		}
		first = refused[0]
		return true
	})
	var row int64
	var createdAt time.Time
	if err := pool.QueryRow(t.Context(), `select id, created_at from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = 'refresh-held'`, issue).Scan(&row, &createdAt); err != nil {
		t.Fatalf("read the issue-local notice waiting for the architect: %v", err)
	}
	testwait.Eventually(t, "the refused publication to keep its row for retry", func() bool {
		var attempts int
		return pool.QueryRow(t.Context(), `select attempts from outbox where id = $1`, row).Scan(&attempts) == nil && attempts > 0
	})
	if count := refreshRows(); count != 1 {
		t.Fatalf("held-refresh outbox rows = %d, want only the issue's notice", count)
	}
	if first.Message != message || first.DedupeKey != fmt.Sprintf("legion-outbox:%d:%d", row, createdAt.UnixMicro()) {
		t.Fatalf("held-refresh publication = %+v, want %q under outbox row %d created at %s", first, message, row, createdAt)
	}
	var payload struct {
		Kind      string      `json:"kind"`
		Role      claim.Role  `json:"role"`
		Claim     claim.Token `json:"claim"`
		HeldSince time.Time   `json:"heldSince"`
		Reason    string      `json:"reason"`
	}
	if err := json.Unmarshal([]byte(first.Payload), &payload); err != nil {
		t.Fatalf("decode held-refresh notice: %v", err)
	}
	if payload.Kind != kind || payload.Role != stale.Role || payload.Claim != worker ||
		payload.HeldSince.Before(now) || payload.HeldSince.After(time.Now()) || !strings.Contains(payload.Reason, "turn") {
		t.Fatalf("held-refresh payload = %+v, want the implementer's active turn and first hold time", payload)
	}
	if c := d.claim(worker); c.State != "running" || !c.InTurn || c.Generation != 1 || len(resumesOf(rt, worker)) != 0 {
		t.Fatalf("held worker = %+v, want generation 1 running in its turn with no refresh launch", c)
	}
	for _, call := range rt.CallsOf("Stop") {
		if call.Locator.Claim == worker {
			t.Fatalf("the runtime stopped %s while the refresh was held", worker)
		}
	}

	d.stop()
	rebindHeldPorts(t, &cfg)
	rt = fake.NewRuntime()
	listener.holds(string(owner), "ses_recovered_architect")
	d, sup := boot(rt)
	machine, found := sup.Machine(worker)
	if !found {
		t.Fatal("the restarted daemon did not restore the held claim")
	}
	handleAll(t, machine, supervise.StalePlugin{Claim: worker, Trigger: "sweep"})
	testwait.Eventually(t, "the recovered architect to accept the retained notice", func() bool {
		return len(refreshPublications(listener.acceptedOn(topic))) != 0
	})
	handleAll(t, machine, supervise.StreamTurnEnd{Claim: worker})
	testwait.Eventually(t, "the worker's held refresh to run once its turn ends", func() bool {
		return d.claim(worker).Generation == 2 && len(resumesOf(rt, worker)) == 1
	})
	wantStoppedBeforeResumed(t, rt, *stale.Locator)
	testwait.Eventually(t, "the outbox to settle the accepted notice", func() bool { return refreshRows() == 0 })
	d.stop()

	listener.mu.Lock()
	accepted, refused := refreshPublications(listener.accepted), refreshPublications(listener.refused)
	listener.mu.Unlock()
	sameNotice := func(attempt listenerPublish) bool {
		attempt.DedupeKey = first.DedupeKey
		return attempt == first
	}
	if len(accepted) != 1 || !sameNotice(accepted[0]) || accepted[0].DedupeKey != record.AfterRefusals(first.DedupeKey, len(refused)) {
		t.Fatalf("accepted held-refresh publications = %+v, want exactly the original issue notice %+v under the key its %d refusals raised it to",
			accepted, first, len(refused))
	}
	for at, attempt := range refused {
		if !sameNotice(attempt) || attempt.DedupeKey != record.AfterRefusals(first.DedupeKey, at) {
			t.Fatalf("held-refresh retry or copy %d = %+v, want the original issue route and payload %+v under the key of its %d earlier refusals",
				at, attempt, first, at)
		}
	}
	for _, line := range loggedLines(t, logs.String(), alertline.Message) {
		if strings.HasPrefix(fmt.Sprint(line["kind"]), kind) {
			t.Fatalf("held refresh published a deployment alert: %+v", line)
		}
	}
}

func TestAHeldRefreshNoticeWaitsForAnActiveRootWithoutAQueuedArchitectStart(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, root.Key, supervise.StateFailed)
	topic := architectTopic(t, root.Key)
	publisher := &holderPublisher{}
	publisher.setAbsent(topic)
	now := time.Now().UTC()
	runner := &outbox{pool: pool, records: records, supervisor: sup, notices: publisher,
		log: quietLogger(), project: "legion", dispatchProject: "LEGION", now: func() time.Time { return now },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	enqueueOutbox(t, pool, records, record.OutboxRow{
		Issue: root.Key, Kind: record.OutboxKindNotice, NextAt: now,
		Payload: json.RawMessage(fmt.Sprintf(`{"kind":"refresh-held","role":"implementer","heldSince":%q,"reason":"Its refresh waits for the turn to end."}`,
			now.Format(time.RFC3339Nano))),
	})

	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the notice with a failed architect: %v", err)
	}
	attempts, delivered := publisher.snapshot()
	if remaining := outboxRows(t, pool); attempts != 1 || len(delivered) != 0 || remaining != 1 {
		t.Fatalf("vacant role: %d publishes, %d deliveries and %d rows left, want one refused publish and one retained row", attempts, len(delivered), remaining)
	}

	now = now.Add(time.Hour)
	publisher.setAbsent()
	publisher.holdBy(func() string { return "ses_recovered_architect" })
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("retry the notice with a recovered architect: %v", err)
	}
	attempts, delivered = publisher.snapshot()
	if remaining := outboxRows(t, pool); attempts != 2 || len(delivered) != 1 || remaining != 0 {
		t.Fatalf("recovered role: %d publishes, %d deliveries and %d rows left, want the second publish delivered and its row settled", attempts, len(delivered), remaining)
	}
	if got := delivered[0]; got.topic != topic || got.holder != "ses_recovered_architect" || got.message != "refresh-held on "+root.Key {
		t.Fatalf("recovered architect received %+v, want the held refresh on %s", got, topic)
	}
}
