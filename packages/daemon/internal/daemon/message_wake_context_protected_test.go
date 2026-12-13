package daemon

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestMessageWakeContextDoesNotConsumeProtectedInputs(t *testing.T) {
	t.Parallel()
	requireMessageContextDatabase(t)
	losses := []struct {
		name string
		work supervise.EndedWork
	}{
		{name: "cut-turn", work: supervise.EndedWork{Turn: true, Reported: true}},
		{name: "cut-task-turn", work: supervise.EndedWork{Turn: true, TaskTurn: true, Reported: true}},
		{name: "subagent", work: supervise.EndedWork{Background: true, Kinds: []string{"subagent"}, Reported: true}},
		{name: "background-job", work: supervise.EndedWork{Background: true, Kinds: []string{"async-job"}, Reported: true}},
		{name: "unknown-report", work: supervise.EndedWork{Reported: false}},
		{name: "earlier-untold", work: supervise.EndedWork{Turn: true, Background: true, Kinds: []string{"subagent", "async-job"}, Reported: false,
			Earlier: &supervise.EndedWork{At: time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC), Cause: "an earlier process stopped", Generation: 1, TaskTurn: true, Turn: true, Reported: true}}},
	}
	for _, task := range []string{"phase", "retro", "production-check-look", "root-held"} {
		for _, loss := range losses {
			t.Run(task+"/"+loss.name, func(t *testing.T) {
				rig, conn := newMessageContextInputRig(t, task, loss.work, false)
				before := readMessageContextInputs(t, rig)
				for _, kind := range messageContextKinds {
					row := queueMessageContextStart(t, rig, kind, true)
					if err := rig.runner.execute(context.Background(), row); err != nil {
						t.Fatalf("save %s context alongside %s and %s: %v", kind, task, loss.name, err)
					}
					saveMessageContext(t, rig, row)
					wantMessageContextInputs(t, rig, before, "after saving "+kind+" context")
				}
				if got := conn.Prompts(); len(got) != 0 {
					t.Fatalf("context produced active prompts before independent delivery: %+v", got)
				}
				messageContextHello(t, rig, conn)
				if task == "root-held" {
					if got := conn.Prompts(); len(got) != 0 {
						t.Fatalf("context released root-held work before the root could hear it: %+v", got)
					}
					wantMessageContextInputs(t, rig, before, "while the root still waits for admission")
					root := rig.issue
					root.Status = "in_progress"
					putOutboxIssue(t, rig.pool, rig.issues, root)
					messageContextHello(t, rig, conn)
				}
				takeMessageContextWork(t, rig, conn, before.claim.Pending.ID)
			})
		}
	}
	t.Run("older-contract-holds-context-without-active-fallback", func(t *testing.T) {
		rig, conn := newMessageContextInputRig(t, "phase", losses[0].work, true)
		before := readMessageContextInputs(t, rig)
		var ids []int64
		for _, kind := range messageContextKinds {
			row := queueMessageContextStart(t, rig, kind, true)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("store context for the older host: %v", err)
			}
			ids = append(ids, row.ID)
		}
		messageContextHello(t, rig, conn)
		wantMessageContextInputs(t, rig, before, "while the old contract holds the independent task")
		if got := conn.Prompts(); len(got) != 0 {
			t.Fatalf("the old host received an active explanation fallback or held work: %+v", got)
		}
		contexts := readMessageContexts(t, rig)
		if len(contexts) != len(messageContextKinds) {
			t.Fatalf("the old host holds %d durable contexts, want %d: %+v", len(contexts), len(messageContextKinds), contexts)
		}
		rig.sup.stop()
		held := before.claim
		held.PluginContract = api.DaemonAPIVersion()
		if err := rig.st.PutClaim(context.Background(), held); err != nil {
			t.Fatal(err)
		}
		restoreMessageContextRig(t, rig, false)
		conn = fake.NewConn()
		messageContextHello(t, rig, conn)
		takeMessageContextWork(t, rig, conn, held.Pending.ID)
		for _, id := range ids {
			if _, err := store.SaveWakeContexts(context.Background(), rig.pool, rig.token, []int64{id, id}); err != nil {
				t.Fatalf("save the context after host refresh: %v", err)
			}
		}
		if got := readMessageContexts(t, rig); len(got) != 0 {
			t.Fatalf("the refreshed host left saved context pending: %+v", got)
		}
	})
	t.Run("other-wake-starts-stay-active", testMessageContextProtectedWakes)
}

var messageContextKinds = []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic}

func requireMessageContextDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the wake-context preservation proof")
	}
}

func newMessageContextInputRig(t *testing.T, task string, ended supervise.EndedWork, oldContract bool) (*idleRig, *fake.Conn) {
	t.Helper()
	rig := newIdleRig(t)
	rig.sup.stop()
	held := rig.machine.Claim()
	held.Generation++
	pending := *held.Pending
	pending.Entry, pending.Task = 17, "the independent "+task+" task"
	pending.Interrupted = ended.TaskTurn
	held.GivenEntry, held.ServedEntry = 17, 13
	held.EndedWork = ended
	held.EndedWork.At = time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	held.EndedWork.Cause, held.EndedWork.Generation = "its process stopped before the wake", held.Generation-1
	if oldContract {
		held.PluginContract = api.DaemonAPIVersion() - 1
	}
	switch task {
	case "retro":
		pending.Phase, pending.RetroRun = "", 1
	case "production-check-look":
		pending.Phase = ""
		pending.CheckLook = supervise.CheckLook{Look: 2, OpenedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
		pending.LookID = "independent-production-look"
	case "root-held":
		held.Token = mustClaimToken(t, rig.issue.Key, claim.RoleArchitect)
		held.Role, held.Session, held.SessionFile = claim.RoleArchitect, "ses-context-architect", "/sessions/context-architect.jsonl"
		pending.Phase = ""
		rig.issue.Status, rig.issue.Phase, rig.issue.HandedOver = "todo", phase.Admitted, true
		putOutboxIssue(t, rig.pool, rig.issues, rig.issue)
	}
	held.Pending = &pending
	if err := rig.st.PutClaimAndDelivery(context.Background(), held, pending); err != nil {
		t.Fatalf("seed %s and its untold loss: %v", task, err)
	}
	rig.token = held.Token
	restoreMessageContextRig(t, rig, oldContract)
	conn := fake.NewConn()
	return rig, conn
}

func restoreMessageContextRig(t *testing.T, rig *idleRig, oldContract bool) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	sup.deps.Store, sup.deps.Runtime, sup.deps.PluginContract = rig.st, rig.rt, api.DaemonAPIVersion()
	sup.deps.PluginRelaunchable = oldContract
	sup.deps.RootHears = rig.w.rootHears
	sup.store = rig.st
	held, found, err := rig.st.ReadClaim(context.Background(), rig.token)
	if err != nil || !found {
		t.Fatalf("read the claim to restore: found %t, %v", found, err)
	}
	if _, err := sup.restore(context.Background(), []supervise.Claim{held}); err != nil {
		t.Fatalf("restore the protected claim: %v", err)
	}
	rig.sup, rig.runner.supervisor = sup, sup
	rig.machine, found = sup.Machine(rig.token)
	if !found {
		t.Fatalf("no restored machine for %s", rig.token)
	}
}

type messageContextInputs struct {
	claim supervise.Claim
	row   string
}

func readMessageContextInputs(t *testing.T, rig *idleRig) messageContextInputs {
	t.Helper()
	held, found, err := rig.st.ReadClaim(context.Background(), rig.token)
	if err != nil || !found {
		t.Fatalf("read protected inputs: found %t, %v", found, err)
	}
	var row string
	if err := rig.pool.QueryRow(context.Background(), `select coalesce((select to_jsonb(p)::text
		from pending_task_deliveries p where p.claim_token = $1), '')`, string(rig.token)).Scan(&row); err != nil {
		t.Fatalf("read the independent delivery row: %v", err)
	}
	return messageContextInputs{claim: held, row: row}
}

func wantMessageContextInputs(t *testing.T, rig *idleRig, before messageContextInputs, when string) {
	t.Helper()
	after := readMessageContextInputs(t, rig)
	if after.row != before.row {
		t.Fatalf("%s: saving context confirmed, retired or rewrote independent work:\nbefore %s\nafter  %s", when, before.row, after.row)
	}
	for where, held := range map[string]supervise.Claim{"store": after.claim, "machine": rig.machine.Claim()} {
		if !reflect.DeepEqual(held.Pending, before.claim.Pending) || held.ServingEntry() != before.claim.ServingEntry() ||
			held.GivenEntry != before.claim.GivenEntry || held.ServedEntry != before.claim.ServedEntry ||
			!reflect.DeepEqual(held.DeliveredRows, before.claim.DeliveredRows) || !reflect.DeepEqual(held.EndedWork, before.claim.EndedWork) {
			t.Fatalf("%s: %s consumed protected work or loss state: pending %+v, serving entry %d, loss %+v; want pending %+v, serving entry %d, loss %+v",
				when, where, held.Pending, held.ServingEntry(), held.EndedWork, before.claim.Pending, before.claim.ServingEntry(), before.claim.EndedWork)
		}
	}
}

func queueMessageContextStart(t *testing.T, rig *idleRig, kind string, marked bool) record.OutboxRow {
	t.Helper()
	start := record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: rig.machine.Claim().Role, Generation: 1,
		WakeKind: kind, WakeDetail: "the-independent-event", Task: workflow.WakeTask(kind, "the-independent-event", workflow.StoppedByRelease)}
	if marked {
		start.WakeContext = &record.WakeContext{EventID: "original-" + kind}
	}
	return queueMessageContextRow(t, rig, start)
}

func queueMessageContextRow(t *testing.T, rig *idleRig, start record.SuperviseRequest) record.OutboxRow {
	t.Helper()
	row := mustOutboxRow(t, rig.issue.Key, start, time.Now().UTC())
	enqueueOutbox(t, rig.pool, rig.issues, row)
	if err := rig.pool.QueryRow(context.Background(), `select id, kind, issue, payload, created_at from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id desc limit 1`, rig.issue.Key).
		Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload, &row.CreatedAt); err != nil {
		t.Fatalf("read the serialized start: %v", err)
	}
	return row
}

func readMessageContexts(t *testing.T, rig *idleRig) []store.WakeContext {
	t.Helper()
	rows, err := store.ReadWakeContexts(context.Background(), rig.pool, rig.token)
	if err != nil {
		t.Fatalf("read durable context: %v", err)
	}
	return rows
}

func saveMessageContext(t *testing.T, rig *idleRig, row record.OutboxRow) {
	t.Helper()
	var queued bool
	if err := rig.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, row.ID).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	contexts := readMessageContexts(t, rig)
	if len(contexts) != 1 || contexts[0].ID != row.ID {
		t.Fatalf("the start persisted contexts %+v, want exactly context %d", contexts, row.ID)
	}
	value, err := record.DecodeOutboxPayload(row)
	if err != nil {
		t.Fatal(err)
	}
	start := value.(record.SuperviseRequest)
	if contexts[0].Content != start.Task || contexts[0].Claim != rig.token || contexts[0].WakeKind != start.WakeKind {
		t.Fatalf("context is not the start's composed explanation for its claim: %+v", contexts[0])
	}
	if start.WakeContext != nil && contexts[0].EventID != start.WakeContext.EventID {
		t.Fatalf("context lost its original event identity: %+v", contexts[0])
	}
	if _, err := store.SaveWakeContexts(context.Background(), rig.pool, rig.token, []int64{row.ID, row.ID}); err != nil {
		t.Fatalf("acknowledge only context: %v", err)
	}
	if left := readMessageContexts(t, rig); len(left) != 0 {
		t.Fatalf("saved context remains usable: %+v", left)
	}
	wantMessageContextStartQueued(t, rig, row.ID, queued)
}

func messageContextHello(t *testing.T, rig *idleRig, conn *fake.Conn) {
	t.Helper()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
	handleAll(t, rig.machine, supervise.StreamHello{Claim: rig.token, Generation: rig.machine.Claim().Generation})
}

func takeMessageContextWork(t *testing.T, rig *idleRig, conn *fake.Conn, id string) {
	t.Helper()
	prompts := conn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != id {
		t.Fatalf("independent active delivery = %+v, want protected task %s once and no explanation prompt", prompts, id)
	}
	before := rig.machine.Claim()
	if before.Pending == nil || !before.Pending.ConfirmedAt.IsZero() || before.EndedWork.Told || before.EndedWork.ToldBy != "" {
		t.Fatalf("the active prompt confirmed work or told loss before its turn: %+v", before)
	}
	if !strings.Contains(prompts[0].Message, before.Pending.Task) || !strings.Contains(prompts[0].Message, "ended because "+before.EndedWork.Cause+".") {
		t.Fatalf("the independent prompt lost its actual task or genuine loss notice: %+v", prompts[0])
	}
	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token, DeliveryID: id})
	confirmed := readMessageContextInputs(t, rig).claim
	if confirmed.Pending == nil || confirmed.Pending.ConfirmedAt.IsZero() || !confirmed.EndedWork.Told || confirmed.EndedWork.ToldBy != id {
		t.Fatalf("the independent active turn failed to confirm its task and tell its loss: pending %+v, loss %+v", confirmed.Pending, confirmed.EndedWork)
	}
	handleAll(t, rig.machine, supervise.StreamTurnEnd{Claim: rig.token},
		supervise.StreamPromptResult{Claim: rig.token, DeliveryID: id, AgentInvoked: true})
	if after := readMessageContextInputs(t, rig); after.claim.Pending != nil || after.row != "" {
		t.Fatalf("the independent task's completed turn did not retire its delivery: %+v", after.claim.Pending)
	}
}

func testMessageContextProtectedWakes(t *testing.T) {
	for _, name := range []string{"ci-settlement", "backstop", "pause", "paused-message", "cancelled", "taken-over", "retro"} {
		t.Run(name, func(t *testing.T) {
			if name == "pause" {
				testMessageContextPauseWake(t)
				return
			}
			if name == "retro" {
				testMessageContextRetroWake(t)
				return
			}
			rig, conn := newMessageContextInputRig(t, "phase", supervise.EndedWork{Turn: true, Reported: true}, false)
			row := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatal(err)
			}
			saveMessageContext(t, rig, row)
			messageContextHello(t, rig, conn)
			takeMessageContextWork(t, rig, conn, rig.machine.Claim().Pending.ID)
			base := len(conn.Prompts())
			start := record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleImplementer, Generation: 1}
			switch name {
			case "ci-settlement":
				start.WakeKind, start.WakeDetail = pods.WakeChecks, "head1 failed build"
			case "backstop":
				start.WakeKind, start.WakeDetail = pods.WakeBackstop, "the release's bound"
			case "paused-message":
				start.WakeKind, start.WakeDetail = pods.WakeRoleMessage, "the paused event"
				start.Task = workflow.WakeTask(start.WakeKind, start.WakeDetail, workflow.StoppedByPause)
			case "cancelled":
				resume, err := rig.runner.releaseResume(rig.issue.Key, rig.issue.Tree)(rig.token, claim.RoleImplementer,
					store.IssueRun{Tree: rig.issue.Tree, Generation: 1}, store.DroppedWake{Kind: pods.WakeChecks, Detail: "head1 failed build",
						Task: workflow.WakeTask(pods.WakeChecks, "head1 failed build", workflow.StoppedByRelease)})
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKindSupervise, Payload: resume.Payload})
				if err != nil {
					t.Fatal(err)
				}
				start = decoded.(record.SuperviseRequest)
			case "taken-over":
				start.WakeKind, start.WakeDetail = pods.WakeAgentMessage, "the taken-over event"
				start.Task = workflow.TakenOverWakeTask(start.WakeKind, start.WakeDetail,
					workflow.WakeTask(start.WakeKind, start.WakeDetail, workflow.StoppedByRelease))
			}
			if start.Task == "" {
				start.Task = workflow.WakeTask(start.WakeKind, start.WakeDetail, workflow.StoppedByRelease)
			}
			active := queueMessageContextRow(t, rig, start)
			if err := rig.runner.execute(context.Background(), active); err != nil {
				t.Fatalf("execute protected %s wake: %v", name, err)
			}
			rig.machine.Wait()
			p := rig.machine.Claim().Pending
			prompts := conn.Prompts()[base:]
			if p == nil || p.ID != fmt.Sprintf("outbox:%d", active.ID) || len(prompts) != 1 || prompts[0].DeliveryID != p.ID {
				t.Fatalf("protected %s wake did not deliver active work: pending %+v, prompts %+v", name, p, prompts)
			}
			if got := readMessageContexts(t, rig); len(got) != 0 {
				t.Fatalf("protected %s wake was converted to context: %+v", name, got)
			}
			handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token, DeliveryID: p.ID})
			if got := readMessageContextInputs(t, rig).claim.Pending; got == nil || got.ConfirmedAt.IsZero() {
				t.Fatalf("protected %s wake never confirmed at its actual turn: %+v", name, got)
			}
		})
	}
}

func testMessageContextRetroWake(t *testing.T) {
	t.Helper()
	root := retroRunningTree()
	r := newRetroOutboxRig(t, []record.Issue{root})
	machine, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByReleased)
	rig := &idleRig{pool: r.pool, st: r.st, issues: r.records, runner: r.runner, sup: r.sup, issue: root, token: token, machine: machine}
	contextRow := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
	if err := r.runner.execute(r.ctx, contextRow); err != nil {
		t.Fatalf("save context before the protected retro wake: %v", err)
	}
	saveMessageContext(t, rig, contextRow)
	messageContextBoot(t, rig)
	if prompts := r.promptsOf(token); len(prompts) != 0 {
		t.Fatalf("ordinary context prompted the architect before its retro wake: %+v", prompts)
	}
	root = checkRoot()
	putOutboxIssue(t, r.pool, r.records, root)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	row := retroWakeRow(t, root, contextRow.ID+1)
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the protected retro wake: %v", err)
	}
	machine.Wait()
	p := machine.Claim().Pending
	if p == nil || !p.RetroWake() || len(r.promptsOf(token)) != 1 {
		t.Fatalf("the retro wake lost its active task: %+v, prompts %+v", p, r.promptsOf(token))
	}
	if contexts, err := store.ReadWakeContexts(r.ctx, r.pool, token); err != nil || len(contexts) != 0 {
		t.Fatalf("the retro wake became context: %+v, %v", contexts, err)
	}
	takeHeldTask(r.ctx, t, machine, token)
	if got := machine.Claim().Pending; got == nil || got.ConfirmedAt.IsZero() {
		t.Fatalf("the retro wake's real turn did not confirm its task: %+v", got)
	}
}

func testMessageContextPauseWake(t *testing.T) {
	t.Helper()
	rig, conn := newMessageContextInputRig(t, "phase", supervise.EndedWork{Turn: true, Reported: true}, false)
	before := readMessageContextInputs(t, rig)
	row := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
	if err := rig.runner.execute(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	saveMessageContext(t, rig, row)
	wantMessageContextInputs(t, rig, before, "before the pause's owed launch")
	pause := openLegionPause(t, rig.pool, time.Now().UTC())
	handleAll(t, rig.machine, supervise.RequestSuspend{Claim: rig.token, By: supervise.SuspendedByReleased, Pause: pause,
		Reason: "the project's pause stopped a launch that was owed"})
	endLegionPause(t, rig.pool, pause, time.Now().UTC())
	active := queueMessageContextRow(t, rig, workflow.PauseWakeRow(rig.issue, claim.RoleImplementer, pause))
	if err := rig.runner.execute(context.Background(), active); err != nil {
		t.Fatalf("execute the pause's owed launch: %v", err)
	}
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
	messageContextBoot(t, rig)
	if p := rig.machine.Claim().Pending; p == nil || p.ID != before.claim.Pending.ID || len(conn.Prompts()) != 1 ||
		conn.Prompts()[0].DeliveryID != p.ID {
		t.Fatalf("the pause's owed launch suppressed the independent task: %+v, prompts %+v", p, conn.Prompts())
	}
	if got := readMessageContexts(t, rig); len(got) != 0 {
		t.Fatalf("the pause's owed launch became context: %+v", got)
	}
	finishMessageContextActiveTask(t, rig.machine, rig.token, before.claim.Pending.ID)
}
