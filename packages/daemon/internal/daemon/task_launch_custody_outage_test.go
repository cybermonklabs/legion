package daemon

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// One agent of an issue is in a turn on its task when Dispatch cannot be reached. The daemon
// stops nothing: the agent keeps its process and its turn. A second task of the issue is ready,
// and its launch waits: no process starts and no agent gets its task until Dispatch confirms the
// launch. Once Dispatch answers again, the second launch starts once and gets its task once.
func TestAWriterKeepsItsTurnThroughADispatchOutageAndTheNextLaunchStartsOnceConfirmed(t *testing.T) {
	t.Parallel()
	const writerAttempt, nextAttempt = "00000000-0000-4000-8000-0000000000c1", "00000000-0000-4000-8000-0000000000c2"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	stateDir := t.TempDir()
	composer, err := prompts.New(stateDir)
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.Specs = specs{stateDir: stateDir, project: r.project, runtimeName: "tmux", prompts: composer,
		repository: func(context.Context, string) (launchRepository, error) {
			return launchRepository{Repo: ghrepo.MustParse(custodyOutageRepository), DefaultBranch: "main"}, nil
		}}
	client := &custodyOutageDispatch{confirmed: map[string][]report.Binding{}}
	w := &workflowRuntime{bootStore: st, pool: st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: "LEGION",
		projectID: r.project, outbox: &outbox{supervisor: r.sup}, limits: r.sup.deps.Limits, log: quietLogger()}

	placement := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: custodyOutageRepository}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
	slots := map[string]dispatch.WorkflowTaskSlot{}
	for _, task := range []struct {
		attempt    string
		definition dispatch.WorkflowTask
	}{
		{writerAttempt, dispatch.WorkflowTask{ID: "build", Role: "implementer"}},
		{nextAttempt, dispatch.WorkflowTask{ID: "test", Role: "tester"}},
	} {
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.definition.ID, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
			t.Fatal(err)
		}
		snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: task.attempt, TaskKey: task.definition.ID,
			TeamRun: take.TeamRun, Definition: task.definition, Current: true})
		slots[task.definition.ID] = dispatch.WorkflowTaskSlot{Key: task.definition.ID, TeamRun: take.TeamRun, Attempt: task.attempt,
			LaunchReady: true, ReadinessRevision: 6}
	}
	reconcile := func(key, stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slots[key]); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	latest := func(task, attempt string) store.SavedTaskLaunch {
		t.Helper()
		l, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, task, attempt)
		if err != nil || !found {
			t.Fatalf("read the latest launch of task %s: found %t, %v", task, found, err)
		}
		return l
	}
	persisted := func(token claim.Token) supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the claim %s: found %t, %v", token, found, err)
		}
		return c
	}
	machineOf := func(token claim.Token) *supervise.Machine {
		t.Helper()
		m, unpin, found, err := r.sup.MachineOf(ctx, token)
		if err != nil || !found {
			t.Fatalf("load the machine of %s: found %t, %v", token, found, err)
		}
		t.Cleanup(unpin)
		return m
	}
	bound := func(at int, session string) {
		snapshot.Attempts[at].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement, Session: session,
			ReportWriteRoute: report.DurableWriteRoute}}
	}

	reconcile("build", "start the writer's task")
	writer := latest("build", writerAttempt)
	if writer.ProcessGeneration == 0 || writer.ProcessLocator == nil || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("the writer's launch = %+v after %d starts, want one process", writer, len(r.rt.CallsOf("Spawn")))
	}
	writing := machineOf(writer.Claim)
	writerConn := fake.NewConn()
	r.conns.Register(writer.Claim, writerConn)
	r.sayReady(writer.Claim, writing)
	bound(0, "")
	reconcile("build", "give the writer its task")
	writing.Wait()
	task := persisted(writer.Claim).Pending
	if task == nil || task.ID != writer.BindingID || len(writerConn.Prompts()) != 1 {
		t.Fatalf("the writer holds %+v and was sent %d tasks, want its launch's task once", task, len(writerConn.Prompts()))
	}
	if err := writing.Handle(ctx, supervise.StreamTurnStart{Claim: writer.Claim, DeliveryID: task.ID}); err != nil {
		t.Fatal(err)
	}
	before := persisted(writer.Claim)
	if before.State != supervise.StateWorking || before.Session == "" || before.Locator == nil {
		t.Fatalf("the writer is %+v, want it in its turn", before)
	}
	bound(0, before.Session)
	keepsWriting := func(stage string) {
		t.Helper()
		writing.Wait()
		now := persisted(writer.Claim)
		if now.State != supervise.StateWorking || now.Generation != before.Generation || now.Session != before.Session ||
			now.Locator == nil || now.Locator.Incarnation != before.Locator.Incarnation || !now.ProcessEndedAt().IsZero() ||
			now.Pending == nil || now.Pending.ID != task.ID {
			t.Fatalf("%s: the writer is %+v, want the same process of generation %d in the same turn", stage, now, before.Generation)
		}
		if stops, releases := r.rt.CallsOf("Stop"), r.rt.CallsOf("Release"); len(stops) != 0 || len(releases) != 0 || len(writerConn.Prompts()) != 1 {
			t.Fatalf("%s: the runtime was asked for %d stops and %d releases and the writer got %d tasks, want no stop and its one task",
				stage, len(stops), len(releases), len(writerConn.Prompts()))
		}
	}

	for _, outage := range []error{
		&dispatch.Error{Status: http.StatusServiceUnavailable, Code: "RUN_REPORT_BUSY"},
		errors.New("dial tcp 192.0.2.10:443: connect: connection refused"),
	} {
		client.cut(outage)
		for _, key := range []string{"test", "build", "test"} {
			if err := w.launchSelectedTask(ctx, snapshot, slots[key]); key == "test" && !errors.Is(err, outage) {
				t.Fatalf("the launch Dispatch could not confirm during the outage %v returned %v, want the outage", outage, err)
			}
		}
		if spawned := r.rt.CallsOf("Spawn"); len(spawned) != 1 {
			t.Fatalf("during the outage %v the runtime started %+v, want the writer's process alone", outage, spawned)
		}
		keepsWriting("during the outage")
	}
	if asked := client.asked(); asked == 0 {
		t.Fatal("no confirmation reached Dispatch during the outage, so the test saw no launch wait for it")
	}

	client.cut(nil)
	reconcile("test", "start the next launch once Dispatch answers")
	next := latest("test", nextAttempt)
	spawned := r.rt.CallsOf("Spawn")
	if next.ProcessGeneration == 0 || len(spawned) != 2 || spawned[1].Spec.Claim != next.Claim {
		t.Fatalf("after the outage the next launch = %+v with starts %+v, want its one process", next, spawned)
	}
	starting := machineOf(next.Claim)
	nextConn := fake.NewConn()
	r.conns.Register(next.Claim, nextConn)
	r.sayReady(next.Claim, starting)
	bound(1, "")

	outage := &dispatch.Error{Status: http.StatusBadGateway, Code: "UPSTREAM_DOWN"}
	client.cut(outage)
	if err := w.launchSelectedTask(ctx, snapshot, slots["test"]); !errors.Is(err, outage) {
		t.Fatalf("the ready next agent's session confirmation during the outage returned %v, want the outage", err)
	}
	starting.Wait()
	if prompts := nextConn.Prompts(); len(prompts) != 0 || persisted(next.Claim).State == supervise.StateWorking {
		t.Fatalf("the next agent got %+v during the outage, before Dispatch confirmed its session; want no first turn", prompts)
	}
	keepsWriting("during the second outage")

	client.cut(nil)
	reconcile("test", "give the next agent its task once Dispatch confirms its session")
	starting.Wait()
	ready := persisted(next.Claim)
	bound(1, ready.Session)
	for range 3 {
		reconcile("test", "reconcile the started next launch")
		reconcile("build", "reconcile the writer")
	}
	starting.Wait()
	prompts := nextConn.Prompts()
	if len(prompts) != 1 || prompts[0].DeliveryID != next.BindingID || len(r.rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("the next agent got %+v after %d starts, want its launch's task once from one process", prompts, len(r.rt.CallsOf("Spawn")))
	}
	if sessions := client.sessions(nextAttempt); len(sessions) == 0 || sessions[len(sessions)-1] != ready.Session {
		t.Fatalf("Dispatch confirmed the next launch with the sessions %q, want the ready agent's %q", sessions, ready.Session)
	}
	keepsWriting("after the outage")
}

const custodyOutageRepository = "acme/widgets"

type custodyOutageDispatch struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	mu        sync.Mutex
	down      error
	tries     int
	confirmed map[string][]report.Binding
}

func (d *custodyOutageDispatch) cut(down error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.down = down
}

func (d *custodyOutageDispatch) asked() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.tries
}

func (d *custodyOutageDispatch) sessions(attempt string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	var sessions []string
	for _, binding := range d.confirmed[attempt] {
		if binding.Session != "" {
			sessions = append(sessions, binding.Session)
		}
	}
	return sessions
}

func (*custodyOutageDispatch) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (d *custodyOutageDispatch) ConfirmTaskLaunch(_ context.Context, issue, attempt string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		d.tries++
		return report.Confirmation{}, d.down
	}
	d.confirmed[attempt] = append(d.confirmed[attempt], binding)
	confirmed := report.Confirmation{ReportWriteRoute: report.DurableWriteRoute,
		Placement: &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: custodyOutageRepository}}
	if binding.TaskText != nil {
		at := time.Now().UTC()
		confirmed.TaskText = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &at}
	}
	return confirmed, nil
}

func (d *custodyOutageDispatch) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.down != nil {
		return false, d.down
	}
	return true, nil
}
