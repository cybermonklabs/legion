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
	for _, task := range []string{"phase", "retro", "production-check-look", "root-held"} {
		for _, loss := range messageContextLosses {
			t.Run(task+"/"+loss.name, func(t *testing.T) {
				rig, conn := newMessageContextInputRig(t, task, loss, false)
				before := readMessageContextInputs(t, rig)
				for _, kind := range messageContextKinds {
					row := queueMessageContextStart(t, rig, kind, true)
					if err := rig.runner.execute(context.Background(), row); err != nil {
						t.Fatalf("save %s context beside %s work and a %s loss: %v", kind, task, loss.name, err)
					}
					saveMessageContext(t, rig, row)
					wantMessageContextInputs(t, rig, before, "after saving "+kind+" context")
				}
				messageContextBoot(t, rig, conn)
				if task == "root-held" {
					if got := conn.Prompts(); len(got) != 0 {
						t.Fatalf("the root's task went out while its root waits for a slot: %+v", got)
					}
					wantMessageContextInputs(t, rig, before, "while the root still waits for its slot")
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
		rig, conn := newMessageContextInputRig(t, "phase", messageContextLosses[0], true)
		before := readMessageContextInputs(t, rig)
		var ids []int64
		for _, kind := range messageContextKinds {
			row := queueMessageContextStart(t, rig, kind, true)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("store %s context for the older host: %v", kind, err)
			}
			ids = append(ids, row.ID)
		}
		messageContextHello(t, rig, conn)
		wantMessageContextInputs(t, rig, before, "while the older contract holds the independent task")
		if got := conn.Prompts(); len(got) != 0 {
			t.Fatalf("the older host was sent an explanation fallback or its held work: %+v", got)
		}
		if got := readMessageContexts(t, rig); len(got) != len(ids) {
			t.Fatalf("the older host holds %d durable contexts, want %d: %+v", len(got), len(ids), got)
		}
		rig.sup.stop()
		refreshed := readMessageContextInputs(t, rig).claim
		refreshed.PluginContract = api.DaemonAPIVersion()
		if err := rig.st.PutClaim(context.Background(), refreshed); err != nil {
			t.Fatalf("record the replacement's registration on this daemon's contract: %v", err)
		}
		restoreMessageContextRig(t, rig, false)
		conn = fake.NewConn()
		messageContextHello(t, rig, conn)
		takeMessageContextWork(t, rig, conn, before.claim.Pending.ID)
		if acked, err := store.SaveWakeContexts(context.Background(), rig.pool, rig.token, append(ids, ids...)); err != nil || len(acked) != len(ids) {
			t.Fatalf("the refreshed host's saves = %+v, %v; want each held context acknowledged once", acked, err)
		}
		if got := readMessageContexts(t, rig); len(got) != 0 {
			t.Fatalf("the refreshed host left saved context pending: %+v", got)
		}
	})
	t.Run("other-wake-starts-stay-active", testMessageContextProtectedWakes)
}

var messageContextKinds = []string{pods.WakeRoleMessage, pods.WakeAgentMessage, pods.WakeFollowedTopic}

type messageContextLoss struct {
	name    string
	work    supervise.EndedWork
	earlier bool
}

var messageContextLosses = []messageContextLoss{
	{name: "cut-turn", work: supervise.EndedWork{Turn: true, Reported: true}},
	{name: "cut-task-turn", work: supervise.EndedWork{Turn: true, TaskTurn: true, Reported: true}},
	{name: "subagent", work: supervise.EndedWork{Background: true, Kinds: []string{"subagent"}, Reported: true}},
	{name: "background-job", work: supervise.EndedWork{Background: true, Kinds: []string{"async-job"}, Reported: true}},
	{name: "unknown-report", work: supervise.EndedWork{Turn: true}},
	{name: "earlier-untold", work: supervise.EndedWork{Turn: true, Background: true, Kinds: []string{"subagent", "async-job"}}, earlier: true},
}

// requireMessageContextDatabase fails rather than skips: these rows are required proof, and a
// skipped Go test would read as a pass in the race shares.
func requireMessageContextDatabase(t *testing.T) {
	t.Helper()
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("LEGION_TEST_PG_DSN is required for the wake-context preservation proof")
	}
}

func newMessageContextInputRig(t *testing.T, task string, loss messageContextLoss, oldContract bool) (*idleRig, *fake.Conn) {
	t.Helper()
	rig := newIdleRig(t)
	rig.sup.stop()
	held := rig.machine.Claim()
	pending := *held.Pending
	pending.Entry, pending.Task = 17, "the independent "+task+" task"
	pending.Interrupted = loss.work.TaskTurn
	held.GivenEntry, held.ServedEntry = 17, 13
	if oldContract {
		held.PluginContract = api.DaemonAPIVersion() - 1
	} else {
		held.Generation++
		held.State, held.SuspendedBy, held.Locator = supervise.StateSuspended, supervise.SuspendedByReleased, nil
	}
	held.EndedWork = loss.work
	held.EndedWork.At = time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	held.EndedWork.Cause, held.EndedWork.Generation = "its process stopped before the wake", held.Generation
	if loss.earlier {
		held.EndedWork.Generation--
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
		t.Fatalf("seed the %s work and its untold loss: %v", task, err)
	}
	rig.token = held.Token
	restoreMessageContextRig(t, rig, oldContract)
	return rig, fake.NewConn()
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
	if rig.machine, found = sup.Machine(rig.token); !found {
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
		t.Fatalf("read the protected inputs: found %t, %v", found, err)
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
		t.Fatalf("%s: context confirmed, retired or rewrote the independent delivery:\nbefore %s\nafter  %s", when, before.row, after.row)
	}
	for where, held := range map[string]supervise.Claim{"store": after.claim, "machine": rig.machine.Claim()} {
		if !reflect.DeepEqual(held.Pending, before.claim.Pending) || held.ServingEntry() != before.claim.ServingEntry() ||
			held.GivenEntry != before.claim.GivenEntry || held.ServedEntry != before.claim.ServedEntry ||
			!reflect.DeepEqual(held.DeliveredRows, before.claim.DeliveredRows) || !reflect.DeepEqual(held.EndedWork, before.claim.EndedWork) {
			t.Fatalf("%s: the %s's claim consumed protected work or loss: pending %+v, serving entry %d, loss %+v; want pending %+v, serving entry %d, loss %+v",
				when, where, held.Pending, held.ServingEntry(), held.EndedWork, before.claim.Pending, before.claim.ServingEntry(), before.claim.EndedWork)
		}
	}
}

func queueMessageContextStart(t *testing.T, rig *idleRig, kind string, marked bool) record.OutboxRow {
	t.Helper()
	role := rig.machine.Claim().Role
	start := record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: role, Generation: rig.issue.GenerationOf("start", role),
		WakeKind: kind, WakeDetail: "the-independent-event", Task: workflow.WakeTask(kind, "the-independent-event", workflow.StoppedByRelease)}
	if marked {
		start.WakeContext = &record.WakeContext{EventID: "original-" + kind}
	}
	return queueMessageContextRow(t, rig, start)
}

func queueMessageContextRow(t *testing.T, rig *idleRig, start record.SuperviseRequest) record.OutboxRow {
	t.Helper()
	enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, rig.issue.Key, start, time.Now().UTC()))
	var row record.OutboxRow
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
		t.Fatalf("context %+v is not start %d's composed explanation for %s", contexts[0], row.ID, rig.token)
	}
	if start.WakeContext != nil && contexts[0].EventID != start.WakeContext.EventID {
		t.Fatalf("context lost its original event identity: %+v", contexts[0])
	}
	if _, err := store.SaveWakeContexts(context.Background(), rig.pool, rig.token, []int64{row.ID, row.ID}); err != nil {
		t.Fatalf("acknowledge the context: %v", err)
	}
	if left := readMessageContexts(t, rig); len(left) != 0 {
		t.Fatalf("saved context remains unsaved: %+v", left)
	}
	wantMessageContextStartQueued(t, rig, row.ID, queued)
}

func wantMessageContextStartQueued(t *testing.T, rig *idleRig, id int64, want bool) {
	t.Helper()
	var queued bool
	if err := rig.pool.QueryRow(context.Background(), `select exists (select 1 from outbox where id = $1)`, id).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != want {
		t.Fatalf("start %d unfinished = %t, want %t", id, queued, want)
	}
}

func messageContextBoot(t *testing.T, rig *idleRig, conn *fake.Conn) {
	t.Helper()
	rig.sup.deps.Conns.(*fake.Conns).Register(rig.token, conn)
	rig.machine.Wait()
	held := rig.machine.Claim()
	handleAll(t, rig.machine,
		supervise.StreamHello{Claim: rig.token, Generation: held.Generation},
		supervise.RequestRegister{Claim: rig.token, Generation: held.Generation, Session: held.Session, SessionFile: held.SessionFile,
			PluginContract: api.DaemonAPIVersion(), CapabilityHash: []byte("wake-context-test-capability")},
		supervise.RequestReady{Claim: rig.token, Generation: held.Generation, Session: held.Session})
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
		t.Fatalf("active delivery = %+v, want protected task %s once and no explanation prompt", prompts, id)
	}
	before := rig.machine.Claim()
	if before.Pending == nil || !before.Pending.ConfirmedAt.IsZero() || before.EndedWork.Told || before.EndedWork.ToldBy != "" {
		t.Fatalf("the send confirmed work or told the loss before its turn: pending %+v, loss %+v", before.Pending, before.EndedWork)
	}
	if !strings.Contains(prompts[0].Message, before.Pending.Task) || !strings.Contains(prompts[0].Message, "ended because "+before.EndedWork.Cause+".") {
		t.Fatalf("the active prompt lost its task or its loss notice: %q", prompts[0].Message)
	}
	handleAll(t, rig.machine, supervise.StreamTurnStart{Claim: rig.token, DeliveryID: id})
	confirmed := readMessageContextInputs(t, rig).claim
	if confirmed.Pending == nil || confirmed.Pending.ConfirmedAt.IsZero() || confirmed.ServingEntry() != before.Pending.Entry ||
		!confirmed.EndedWork.Told || confirmed.EndedWork.ToldBy != id {
		t.Fatalf("the active turn did not confirm its task and tell its loss: pending %+v, loss %+v", confirmed.Pending, confirmed.EndedWork)
	}
	finishMessageContextActiveTask(t, rig.machine, rig.token, id)
	if after := readMessageContextInputs(t, rig); after.claim.Pending != nil || after.row != "" {
		t.Fatalf("the task's ended turn did not retire its delivery: %+v", after.claim.Pending)
	}
}

func finishMessageContextActiveTask(t *testing.T, machine *supervise.Machine, token claim.Token, id string) {
	t.Helper()
	if p := machine.Claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		handleAll(t, machine, supervise.StreamTurnStart{Claim: token, DeliveryID: id})
	}
	if p := machine.Claim().Pending; p == nil || p.ID != id || p.ConfirmedAt.IsZero() {
		t.Fatalf("active task %s did not confirm on its turn: %+v", id, p)
	}
	handleAll(t, machine, supervise.StreamTurnEnd{Claim: token}, supervise.StreamPromptResult{Claim: token, DeliveryID: id, AgentInvoked: true})
	if p := machine.Claim().Pending; p != nil {
		t.Fatalf("active task %s did not retire after its turn: %+v", id, p)
	}
}

func testMessageContextProtectedWakes(t *testing.T) {
	const detail = "the protected event"
	released := func(kind string) string { return workflow.WakeTask(kind, detail, workflow.StoppedByRelease) }
	type wakeCase struct {
		name  string
		start func(*idleRig) record.SuperviseRequest
	}
	wake := func(kind, task string) func(*idleRig) record.SuperviseRequest {
		return func(rig *idleRig) record.SuperviseRequest {
			return record.SuperviseRequest{Op: "start", Tree: rig.issue.Tree, Role: claim.RoleImplementer,
				Generation: rig.issue.GenerationOf("start", claim.RoleImplementer), WakeKind: kind, WakeDetail: detail, Task: task}
		}
	}
	cases := []wakeCase{
		{name: "ci-settlement", start: wake(pods.WakeChecks, released(pods.WakeChecks))},
		{name: "backstop", start: wake(pods.WakeBackstop, released(pods.WakeBackstop))},
		{name: "cancelled", start: func(rig *idleRig) record.SuperviseRequest {
			resume, err := rig.runner.releaseResume(rig.issue.Key, rig.issue.Tree)(rig.token, claim.RoleImplementer,
				store.IssueRun{Tree: rig.issue.Tree, Generation: rig.issue.Generation},
				store.DroppedWake{Kind: pods.WakeChecks, Detail: detail, Task: released(pods.WakeChecks)})
			if err != nil {
				t.Fatalf("build the cancel's resume: %v", err)
			}
			value, err := record.DecodeOutboxPayload(record.OutboxRow{Kind: record.OutboxKind(resume.Kind), Payload: resume.Payload})
			if err != nil {
				t.Fatalf("decode the cancel's resume: %v", err)
			}
			return value.(record.SuperviseRequest)
		}},
	}
	for _, kind := range messageContextKinds {
		cases = append(cases,
			wakeCase{name: "pause/" + kind, start: wake(kind, workflow.WakeTask(kind, detail, workflow.StoppedByPause))},
			wakeCase{name: "taken-over/" + kind, start: wake(kind, workflow.TakenOverWakeTask(kind, detail, released(kind)))})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig, conn := newMessageContextInputRig(t, "phase", messageContextLosses[0], false)
			row := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
			if err := rig.runner.execute(context.Background(), row); err != nil {
				t.Fatalf("save the ordinary context first: %v", err)
			}
			saveMessageContext(t, rig, row)
			messageContextBoot(t, rig, conn)
			takeMessageContextWork(t, rig, conn, rig.machine.Claim().Pending.ID)
			base := len(conn.Prompts())
			active := queueMessageContextRow(t, rig, c.start(rig))
			if err := rig.runner.execute(context.Background(), active); err != nil {
				t.Fatalf("execute the protected %s start: %v", c.name, err)
			}
			rig.machine.Wait()
			p := rig.machine.Claim().Pending
			prompts := conn.Prompts()[base:]
			if p == nil || p.ID != fmt.Sprintf("outbox:%d", active.ID) || len(prompts) != 1 || prompts[0].DeliveryID != p.ID {
				t.Fatalf("the protected %s start delivered pending %+v and prompts %+v, want its own task sent", c.name, p, prompts)
			}
			if got := readMessageContexts(t, rig); len(got) != 0 {
				t.Fatalf("the protected %s start became context: %+v", c.name, got)
			}
			finishMessageContextActiveTask(t, rig.machine, rig.token, p.ID)
		})
	}
	t.Run("retro", testMessageContextRetroWake)
	t.Run("pause-owed-launch", testMessageContextPauseLaunch)
}

func testMessageContextRetroWake(t *testing.T) {
	root := retroRunningTree()
	r := newRetroOutboxRig(t, []record.Issue{root})
	machine, token := r.claimOf(root, claim.RoleArchitect, supervise.StateSuspended, supervise.SuspendedByReleased)
	conn, found := r.sup.deps.Conns.Conn(token)
	if !found {
		t.Fatalf("no connection registered for %s", token)
	}
	rig := &idleRig{pool: r.pool, st: r.st, issues: r.records, runner: r.runner, sup: r.sup, issue: root, token: token, machine: machine}
	contextRow := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
	if err := r.runner.execute(r.ctx, contextRow); err != nil {
		t.Fatalf("save context before the retro wake: %v", err)
	}
	saveMessageContext(t, rig, contextRow)
	messageContextBoot(t, rig, conn.(*fake.Conn))
	if prompts := r.promptsOf(token); len(prompts) != 0 {
		t.Fatalf("ordinary context prompted the architect: %+v", prompts)
	}
	root = checkRoot()
	putOutboxIssue(t, r.pool, r.records, root)
	r.openRetroAfterClose(root, mustClaimToken(t, root.Key, claim.RoleImplementer))
	row := retroWakeRow(t, root, contextRow.ID+1)
	if err := r.runner.execute(r.ctx, row); err != nil {
		t.Fatalf("execute the retro wake: %v", err)
	}
	machine.Wait()
	p := machine.Claim().Pending
	if prompts := r.promptsOf(token); p == nil || !p.RetroWake() || len(prompts) != 1 || prompts[0].DeliveryID != p.ID {
		t.Fatalf("the retro wake delivered pending %+v and prompts %+v, want its active task once", p, prompts)
	}
	if contexts, err := store.ReadWakeContexts(r.ctx, r.pool, token); err != nil || len(contexts) != 0 {
		t.Fatalf("the retro wake became context: %+v, %v", contexts, err)
	}
	takeHeldTask(r.ctx, t, machine, token)
	if got := machine.Claim().Pending; got == nil || got.ID != p.ID || got.ConfirmedAt.IsZero() {
		t.Fatalf("the retro wake's turn did not confirm its task: %+v", got)
	}
}

func testMessageContextPauseLaunch(t *testing.T) {
	rig := newIdleRig(t)
	ctx := context.Background()
	before := readMessageContextInputs(t, rig)
	contextRow := queueMessageContextStart(t, rig, pods.WakeRoleMessage, true)
	if err := rig.runner.execute(ctx, contextRow); err != nil {
		t.Fatalf("save the ordinary context before pausing: %v", err)
	}
	saveMessageContext(t, rig, contextRow)
	wantMessageContextInputs(t, rig, before, "before the pause's owed launch")
	pause := openLegionPause(t, rig.pool, time.Now().UTC())
	handleAll(t, rig.machine, supervise.RequestSuspend{Claim: rig.token, By: supervise.SuspendedByReleased, Pause: pause,
		Reason: "the project's pause stopped its role"})
	if held := rig.machine.Claim(); !held.Released() || held.Pending == nil || held.Pending.ID != before.claim.Pending.ID {
		t.Fatalf("the pause lost the independent task: state %s, pending %+v", held.State, held.Pending)
	}
	endLegionPause(t, rig.pool, pause, time.Now().UTC())
	active := queueMessageContextRow(t, rig, workflow.PauseWakeRow(rig.issue, claim.RoleImplementer, pause))
	if err := rig.runner.execute(ctx, active); err != nil {
		t.Fatalf("execute the pause's owed launch: %v", err)
	}
	conn := fake.NewConn()
	messageContextBoot(t, rig, conn)
	if p := rig.machine.Claim().Pending; p == nil || p.ID != before.claim.Pending.ID || len(conn.Prompts()) != 1 ||
		conn.Prompts()[0].DeliveryID != p.ID {
		t.Fatalf("the pause's owed launch suppressed its task: pending %+v, prompts %+v", p, conn.Prompts())
	}
	if contexts := readMessageContexts(t, rig); len(contexts) != 0 {
		t.Fatalf("the pause's owed launch became context: %+v", contexts)
	}
	finishMessageContextActiveTask(t, rig.machine, rig.token, before.claim.Pending.ID)
}
