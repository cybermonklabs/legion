package daemon

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	turnTaskRepository   = "acme/widgets"
	turnTaskPod          = "pod-1"
	turnTaskFirst        = "first"
	turnTaskFirstAttempt = "4be61017-a103-4c32-9f86-c7dc849da3fb"
	turnTaskNext         = "next"
	turnTaskHead         = "1f2e3d4c5b6a79881f2e3d4c5b6a79881f2e3d4c"
	turnTaskWait         = "0d9f6a52-6f0f-4d1e-8b0e-5f3c1c2b7a10"
	turnTaskSpec         = "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
)

type turnTaskSpecs struct{ supervise.Specs }

func (s turnTaskSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	spec, err := s.Specs.SpawnSpec(ctx, c)
	if err != nil {
		return spec, err
	}
	repository := turnTaskRepository
	if task, ok := taskLaunchFrom(ctx); ok && task.Placement.Repository != "" {
		repository = task.Placement.Repository
	}
	spec.Repository, err = ghrepo.Parse("task placement repository", repository)
	return spec, err
}

type turnTaskBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.RunReports
	st *store.Store

	mu         sync.Mutex
	shown      dispatch.WorkflowSnapshot
	texts      map[claim.TaskLaunch]report.SavedTaskText
	confirmed  map[string]int
	endedWaits []report.WaitEndReason
	answering  func(attempt string, sent report.Binding)
	reading    func()
}

func (b *turnTaskBoard) change(edit func(*dispatch.WorkflowSnapshot)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.shown.Tasks, b.shown.Attempts = slices.Clone(b.shown.Tasks), slices.Clone(b.shown.Attempts)
	for i := range b.shown.Attempts {
		b.shown.Attempts[i].Launches = slices.Clone(b.shown.Attempts[i].Launches)
	}
	edit(&b.shown)
}

func (b *turnTaskBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	reading := b.reading
	b.mu.Unlock()
	if reading != nil {
		reading()
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if issue != b.shown.Issue {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Message: "no issue " + issue}
	}
	return b.shown, nil
}

func (b *turnTaskBoard) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{IssueKey: custodyTestIssue, State: "approved", LatestVersion: 1, Version: new(1)}, nil
}

func (b *turnTaskBoard) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (b *turnTaskBoard) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, sent report.Binding) (report.Confirmation, error) {
	b.mu.Lock()
	answering := b.answering
	b.confirmed[attempt]++
	b.mu.Unlock()
	if answering != nil {
		answering(attempt, sent)
	}
	refused := &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "the confirmation is not of the current launch"}
	var answer report.Confirmation
	err := error(refused)
	b.change(func(shown *dispatch.WorkflowSnapshot) {
		at := slices.IndexFunc(shown.Attempts, func(a dispatch.WorkflowAttempt) bool { return a.ID == attempt })
		if at < 0 || issue != shown.Issue {
			return
		}
		held := &shown.Attempts[at]
		key := claim.TaskLaunch{Issue: issue, Task: held.TaskKey, Attempt: attempt, Launch: number}
		row, readErr := b.st.ReadTaskLaunch(ctx, key, sent.TeamRun)
		if readErr != nil || row.BindingID != sent.BindingID || held.Report != nil {
			err = errors.Join(refused, readErr)
			return
		}
		placement := &report.Placement{Workspace: "issue", PlaceKey: issue, Repository: sent.Repository,
			PullRequest: sent.PullRequest, Revision: sent.Revision}
		if workspace := held.Definition.Workspace; workspace != nil && *workspace != "issue" {
			placement.Workspace, placement.PlaceKey = *workspace, issue+"/"+held.TaskKey
		}
		if _, saved := b.texts[key]; !saved && sent.TaskText != nil {
			now := time.Now()
			b.texts[key] = report.SavedTaskText{Text: sent.TaskText.Text, BoundAt: &now}
		}
		launch := dispatch.WorkflowLaunch{Number: number, BindingID: row.BindingID, Session: sent.Session,
			Placement: placement, ReportWriteRoute: report.DurableWriteRoute}
		if last := len(held.Launches) - 1; last >= 0 && held.Launches[last].Number == number {
			launch.Session = cmp.Or(sent.Session, held.Launches[last].Session)
			held.Launches[last] = launch
		} else {
			held.Launches = append(held.Launches, launch)
		}
		answer = report.Confirmation{Placement: placement, ReportWriteRoute: report.DurableWriteRoute}
		if text, saved := b.texts[key]; saved {
			answer.TaskText = &text
		}
		err = nil
	})
	return answer, err
}

func (b *turnTaskBoard) RetireReportLaunch(_ context.Context, _, attempt string, number uint64) (report.Retirement, error) {
	b.change(func(shown *dispatch.WorkflowSnapshot) {
		for i := range shown.Attempts {
			for j := range shown.Attempts[i].Launches {
				if shown.Attempts[i].ID == attempt && shown.Attempts[i].Launches[j].Number == number {
					shown.Attempts[i].Launches[j].Retired = true
				}
			}
		}
	})
	return report.Retirement{}, nil
}

func (b *turnTaskBoard) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return true, nil
}

func (b *turnTaskBoard) TaskLaunchText(ctx context.Context, key claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	row, err := b.st.ReadTaskLaunch(ctx, key, proof.TeamRun)
	if err != nil || row.TaskLaunchProof != proof || row.Session != session {
		return dispatch.TaskLaunchWord{}, errors.Join(errors.New("the read does not hold this launch"), err)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	word := dispatch.TaskLaunchWord{Eligible: true}
	if text, saved := b.texts[key]; saved {
		word.TaskText = &text
	}
	return word, nil
}

func (b *turnTaskBoard) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("nobody declares a wait here")
}

func (b *turnTaskBoard) EndTaskWait(_ context.Context, _, _ string, end report.TaskWaitEnd) (report.TaskWait, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endedWaits = append(b.endedWaits, end.EndReason)
	return report.TaskWait{}, errors.New("this wait does not end here")
}

func (b *turnTaskBoard) agentReads(key claim.TaskLaunch) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	text := b.texts[key]
	text.ReadAt = &now
	b.texts[key] = text
}

func (b *turnTaskBoard) confirmations(attempt string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.confirmed[attempt]
}

type turnTaskRig struct {
	t       *testing.T
	st      *store.Store
	board   *turnTaskBoard
	role    claim.Role
	command bool

	rig      *issueRig
	registry *taskway.Registry
	runs     *taskwayRuns
	w        *workflowRuntime
	notices  *taskwayNotices
	shuts    context.CancelFunc
	passes   *atomic.Int64

	worker  claim.Token
	machine *supervise.Machine
	conn    *fake.Conn
	first   store.SavedTaskLaunch
	boots   uint64
	ends    uint64
	at      time.Time
	sent    []notify.Message
	heard   []notify.Message
}

func newTurnTaskRig(t *testing.T, role claim.Role, command bool) *turnTaskRig {
	t.Helper()
	ctx := t.Context()
	r := &turnTaskRig{t: t, st: taskCustodyTestStore(t), role: role, command: command, at: time.Now(), conn: fake.NewConn()}
	holdSlot(t, r.st.Pool(), custodyTestIssue)
	r.supervises()
	if _, err := r.st.OpenTreeLifecycle(ctx, r.rig.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	var err error
	if r.worker, err = claim.AgentToken(r.rig.project, custodyTestIssue, claim.Agent(role)); err != nil {
		t.Fatal(err)
	}
	r.rig.conns.Register(r.worker, r.conn)
	if r.machine, _, err = createPinnedForTest(t, r.rig.sup, ctx, supervise.Claim{Token: r.worker, Project: r.rig.project,
		Issue: custodyTestIssue, Tree: custodyTestIssue, Role: role, State: supervise.StateQueued}); err != nil {
		t.Fatal(err)
	}
	if err := r.machine.Handle(ctx, supervise.RequestSpawn{Claim: r.worker}); err != nil {
		t.Fatal(err)
	}
	r.rig.sayReady(r.worker, r.machine)
	c := r.machine.Claim()

	team := r.takes(turnTaskFirst, turnTaskFirstAttempt)
	if r.first, err = r.st.ReserveTaskLaunch(ctx, claim.TaskLaunch{Issue: custodyTestIssue, Task: turnTaskFirst,
		Attempt: turnTaskFirstAttempt, Launch: 1}, team, r.worker); err != nil {
		t.Fatal(err)
	}
	first, next := r.definition(turnTaskFirst), r.definition(turnTaskNext)
	r.board = &turnTaskBoard{st: r.st, confirmed: map[string]int{}, texts: map[claim.TaskLaunch]report.SavedTaskText{},
		shown: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
			Revision: 1, Admission: dispatch.WorkflowAdmission{Eligible: true},
			Plan: &dispatch.WorkflowPlan{ID: "plan-1", Source: "architect", Tasks: []dispatch.WorkflowTask{first, next}},
			Tasks: []dispatch.WorkflowTaskSlot{
				{ID: turnTaskFirst, Key: turnTaskFirst, Role: string(role), TeamRun: team, Attempt: turnTaskFirstAttempt, LaunchReady: true, ReadinessRevision: 6},
				{ID: turnTaskNext, Key: turnTaskNext, Role: string(role), ReadinessRevision: 5},
			},
			Attempts: []dispatch.WorkflowAttempt{{ID: turnTaskFirstAttempt, TaskKey: turnTaskFirst, TeamRun: team, Current: true, Definition: first}}}}
	if role == claim.RoleMerger {
		r.designGate(new(1))
	}
	r.serves()
	r.looks()
	if r.first, err = r.st.ReadTaskLaunch(ctx, r.first.TaskLaunch, team); err != nil || r.first.Session != c.Session {
		t.Fatalf("the agent at rest has the first task as %+v, %v, want it bound to its session", r.first, err)
	}
	if command {
		r.board.agentReads(r.first.TaskLaunch)
		return r
	}
	testwait.Returns(t, "the first task to be typed", r.machine.Wait)
	if prompts := r.conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != r.first.BindingID {
		t.Fatalf("the daemon typed %+v, want the first task", prompts)
	}
	return r
}

func (r *turnTaskRig) designGate(approved *int) {
	r.t.Helper()
	if err := store.Transact(r.t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		return errors.Join(
			records.PutGate(ctx, tx, record.DesignGate{Issue: custodyTestIssue, Step: record.DesignStepSpec, ArtifactID: turnTaskSpec,
				LatestVersion: 1, ApprovedVersion: approved}),
			records.FillTold(ctx, tx, custodyTestIssue, record.AudienceHolder, "", map[record.DesignStep]int{record.DesignStepSpec: 1}, time.Now()))
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *turnTaskRig) definition(task string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: task, Agent: string(r.role), Role: string(r.role), Repository: turnTaskRepository, Text: "Do the " + task + " task."}
}

func (r *turnTaskRig) takes(task, attempt string) string {
	r.t.Helper()
	take, err := r.st.ReserveTaskTake(r.t.Context(), custodyTestIssue, task, 5)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.RecordTaskTake(r.t.Context(), take, attempt); err != nil {
		r.t.Fatal(err)
	}
	return take.TeamRun
}

func (r *turnTaskRig) supervises() {
	rig, registry := newIssueRig(r.t), taskway.NewRegistry()
	if r.rig != nil {
		rig.rt, rig.conns = r.rig.rt, r.rig.conns
		rig.sup.deps.Runtime, rig.sup.deps.Conns = rig.rt, rig.conns
	}
	rig.sup.store, rig.sup.deps.Store = r.st, r.st
	rig.sup.deps.Specs = turnTaskSpecs{rig.sup.deps.Specs}
	rig.sup.deps.TaskClaim, rig.sup.deps.TaskProcessHeld, rig.sup.deps.TaskSessionOwed = r.st.HasTaskClaim, r.st.TaskProcessHeld, r.st.TaskSessionOwed
	rig.sup.deps.AgentRun = func(token claim.Token, generation uint64) bool {
		run, ordered := registry.AgentRun(token)
		return ordered && run.Generation == generation
	}
	r.rig, r.registry = rig, registry
}

func (r *turnTaskRig) serves() {
	r.t.Helper()
	ctx, shuts := context.WithCancel(r.t.Context())
	r.shuts = shuts
	r.boots++
	runs, passes := newTaskwayRuns(), &atomic.Int64{}
	runs.serve(taskway.NewAgents(), r.registry, r.rig.sup.post, r.st, time.Now, quietLogger())
	runs.decide(r.st)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), bootStore: r.st, life: ctx, dispatch: r.board,
		dispatchProject: "LEGION", projectID: r.rig.project, taskEnds: &taskEnds{}, agentRuns: runs, log: quietLogger(), now: time.Now,
		agentProgramOf: agentPrograms(func(claim.Role) bool { return r.command }, onClaudeCode), issueReconcileWake: make(chan struct{}, 1)}
	send := func(_ context.Context, message notify.Message) error {
		r.sent = append(r.sent, message)
		if !slices.ContainsFunc(r.heard, func(known notify.Message) bool { return known.IdempotencyKey == message.IdempotencyKey }) {
			r.heard = append(r.heard, message)
		}
		return nil
	}
	w.outbox = &outbox{pool: r.st.Pool(), records: w.records, now: time.Now, project: r.rig.project, dispatchProject: "LEGION",
		dispatch: r.board, log: quietLogger(), supervisor: r.rig.sup, agentRuns: runs, reportSender: send,
		gatedSteps: config.DesignGateRootIssues.Steps()}
	queue, err := newTaskIssueQueue(w, r.board, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		defer passes.Add(1)
		return w.applyTaskSnapshot(ctx, snapshot, nil, nil)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	queue.life, w.taskIssues = ctx, queue
	r.rig.sup.OnDurableState(w.claimDurableState)
	runs.mu.Lock()
	runs.readIssues = func(token claim.Token) {
		if c, found := r.rig.sup.claimView(token); found {
			go w.wakeTaskClaimSlot(ctx, c)
		}
	}
	runs.mu.Unlock()
	runs.rereads(queue.retryTold)
	r.w, r.runs, r.passes = w, runs, passes
	r.notices = newTaskwayNotices(r.registry, r.st, r.board, w.taskWorkHold, w.declaredWaitStands, send, "LEGION",
		func() time.Time { return r.at }, quietLogger())
	if r.command {
		r.registry.Ordered(r.worker, taskway.Run{Generation: r.machine.Claim().Generation, PodUID: turnTaskPod})
	}
}

func (r *turnTaskRig) restarts() {
	r.t.Helper()
	r.shuts()
	r.rig.sup.stop()
	r.supervises()
	machine, release, found, err := r.rig.sup.MachineOf(r.t.Context(), r.worker)
	if err != nil || !found {
		r.t.Fatalf("the daemon that started again has no claim of %s: %v", r.worker, err)
	}
	r.t.Cleanup(release)
	r.machine = machine
	r.serves()
}

func (r *turnTaskRig) says(turn string) {
	r.t.Helper()
	c := r.machine.Claim()
	r.runs.AgentStateTold(r.worker, turnTaskPod, r.boots, shimwire.LauncherChild{Generation: c.Generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: c.Session, Conversation: c.Session, Turn: turn}})
	want := supervise.StateIdle
	if turn != "" {
		want = supervise.StateWorking
	}
	wantMachineState(r.t, r.rig.sup, r.machine, want, "what its launcher says of the turn "+turn)
}

func (r *turnTaskRig) startsTurn(turn string) {
	r.t.Helper()
	if r.command {
		r.says(turn)
		return
	}
	if err := r.machine.Handle(r.t.Context(), supervise.StreamTurnStart{Claim: r.worker, DeliveryID: r.first.BindingID}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *turnTaskRig) endsTurn(turn string) {
	r.t.Helper()
	before := r.passes.Load()
	if r.command {
		c := r.machine.Claim()
		r.ends++
		if err := r.runs.TurnEnded(r.t.Context(), r.worker, turnTaskPod, shimwire.LauncherTurnEnded{ID: turn, Generation: c.Generation,
			Session: c.Session, End: shimwire.LauncherTurnEnd{Turn: turn, Number: r.ends, Reason: launcherwire.EndReasonCompleted, At: time.Now(),
				Launches: []shimwire.LauncherTaskLaunch{{TaskLaunch: r.first.TaskLaunch, BindingID: r.first.BindingID}}}}); err != nil {
			r.t.Fatal(err)
		}
		r.says("")
	} else {
		for _, ev := range []supervise.Event{
			supervise.StreamTurnEnd{Claim: r.worker},
			supervise.StreamPromptResult{Claim: r.worker, DeliveryID: r.first.BindingID, AgentInvoked: true, Status: "completed"},
		} {
			if err := r.machine.Handle(r.t.Context(), ev); err != nil {
				r.t.Fatalf("%T: %v", ev, err)
			}
		}
	}
	testwait.Eventually(r.t, "the end of the turn to bring a look at the issue", func() bool { return r.passes.Load() > before })
}

func (r *turnTaskRig) looks() {
	r.t.Helper()
	if err := r.w.readAffectedTaskIssue(r.t.Context(), custodyTestIssue); err != nil {
		r.t.Fatalf("look at the issue: %v", err)
	}
}

func (r *turnTaskRig) noticesGo() {
	r.at = r.at.Add(time.Hour)
	r.notices.pass(r.t.Context())
}

func (r *turnTaskRig) firstReported(status string) {
	r.board.change(func(shown *dispatch.WorkflowSnapshot) {
		shown.Attempts[0].Report = &report.Receipt{ID: "report-of-first", Issue: custodyTestIssue, Run: turnTaskFirstAttempt,
			Launch: r.first.Launch, Session: r.first.Session, Status: status}
		shown.Tasks[0].LaunchReady = status != report.Accepted
	})
}

func (r *turnTaskRig) nextBecomesCurrent(edit func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTask)) {
	r.t.Helper()
	team := r.takes(turnTaskNext, custodyTestAttempt)
	r.board.change(func(shown *dispatch.WorkflowSnapshot) {
		definition := r.definition(turnTaskNext)
		if edit != nil {
			edit(shown, &definition)
		}
		shown.Plan = &dispatch.WorkflowPlan{ID: shown.Plan.ID, Source: shown.Plan.Source, Tasks: []dispatch.WorkflowTask{shown.Plan.Tasks[0], definition}}
		shown.Tasks[1] = dispatch.WorkflowTaskSlot{ID: turnTaskNext, Key: turnTaskNext, Role: definition.Role, TeamRun: team,
			Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
		shown.Attempts = append(shown.Attempts, dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: turnTaskNext, TeamRun: team,
			Current: true, Definition: definition})
	})
}

func (r *turnTaskRig) next() store.SavedTaskLaunch {
	r.t.Helper()
	launch, _, err := r.st.LatestTaskLaunch(r.t.Context(), custodyTestIssue, turnTaskNext, custodyTestAttempt)
	if err != nil {
		r.t.Fatal(err)
	}
	return launch
}

func (r *turnTaskRig) processCalls() []string {
	return slices.DeleteFunc(r.rig.rt.Methods(), func(method string) bool { return method == "Probe" || method == "Observe" })
}

func (r *turnTaskRig) starts() int {
	return len(r.rig.rt.CallsOf("Spawn")) + len(r.rig.rt.CallsOf("Resume"))
}

func (r *turnTaskRig) wantNextUntouched(when string, process supervise.Claim, calls []string) {
	r.t.Helper()
	if launch := r.next(); launch.Session != "" || launch.ProcessGeneration != 0 || launch.EndedAt != nil || r.board.confirmations(custodyTestAttempt) != 0 {
		r.t.Fatalf("%s the next task has the launch %+v and %d confirmations, want it bound to nothing", when, launch, r.board.confirmations(custodyTestAttempt))
	}
	r.noticesGo()
	if len(r.sent) != 0 {
		r.t.Fatalf("%s the agent was sent %+v, want no message of a task that is not its own yet", when, r.sent)
	}
	if c := r.machine.Claim(); c.Generation != process.Generation || c.Session != process.Session || !slices.Equal(r.processCalls(), calls) {
		r.t.Fatalf("%s the claim is %+v and the runtime was asked for %v, want the process left alone after %v", when, c, r.processCalls(), calls)
	}
}

func (r *turnTaskRig) wantNextBound(when string, process supervise.Claim) store.SavedTaskLaunch {
	r.t.Helper()
	launch, c := r.next(), r.machine.Claim()
	if process.Session == "" || launch.Session != process.Session || launch.ProcessGeneration != process.Generation || launch.EndedAt != nil ||
		c.Generation != process.Generation || c.Session != process.Session {
		r.t.Fatalf("%s the next task has the launch %+v and the claim is %+v, want the launch bound to the running session %q and its process %d",
			when, launch, c, process.Session, process.Generation)
	}
	if c.Pending != nil {
		r.t.Fatalf("%s the claim holds the delivery %+v, want none for a task that the agent starts itself", when, c.Pending)
	}
	return launch
}

func (r *turnTaskRig) wantOneNotice(when, session string) {
	r.t.Helper()
	if len(r.heard) != 1 || r.heard[0].Target != session || !strings.Contains(r.heard[0].Text, custodyTestAttempt) {
		r.t.Fatalf("%s the agent heard %+v, want one message to %s that names the attempt %s", when, r.heard, session, custodyTestAttempt)
	}
}

// TestAnAgentHearsOfItsNextTaskInItsOpenTurn: an agent reports its task, its turn goes on, and its next task becomes
// current. The daemon binds the task to the running session and sends the message before the turn ends. The end of the
// turn and a daemon that starts again bring no second message, start nothing, and leave the new launch open.
func TestAnAgentHearsOfItsNextTaskInItsOpenTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		role            claim.Role
		reads           bool
		restartsInTurn  bool
		wantRepeatedKey bool
	}{
		{name: "the agent has not read its task", role: claim.RoleImplementer, wantRepeatedKey: true},
		{name: "the agent read its task in the turn", role: claim.RoleImplementer, reads: true},
		{name: "the daemon starts again in the turn", role: claim.RoleImplementer, restartsInTurn: true, wantRepeatedKey: true},
		{name: "the daemon starts again in the turn, and the agent read its task", role: claim.RoleImplementer, reads: true, restartsInTurn: true},
		{name: "the agent is a merger", role: claim.RoleMerger, wantRepeatedKey: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, tc.role, true)
			r.startsTurn("turn-1")
			process, calls := r.machine.Claim(), r.processCalls()
			r.firstReported(report.Accepted)
			r.nextBecomesCurrent(nil)
			r.looks()
			bound := r.wantNextBound("in the turn in which it became current", process)
			r.noticesGo()
			r.wantOneNotice("in the turn", process.Session)
			if state := r.machine.Claim().State; state != supervise.StateWorking {
				t.Fatalf("the claim is %s when the message goes out, want it in its turn", state)
			}
			if tc.reads {
				r.board.agentReads(bound.TaskLaunch)
			}
			unchanged := func(when string) {
				t.Helper()
				r.looks()
				r.noticesGo()
				r.wantOneNotice(when, process.Session)
				if launch := r.wantNextBound(when, process); launch.TaskLaunch != bound.TaskLaunch || launch.Settled || launch.ScopeEnd != nil || launch.ExecutionEndedAt != nil {
					t.Fatalf("%s the launch is %+v, want it open as it was bound: %+v", when, launch, bound)
				}
				if got := r.processCalls(); !slices.Equal(got, calls) {
					t.Fatalf("%s the runtime was asked for %v, want nothing after %v", when, got, calls)
				}
			}
			unchanged("later in the turn")
			if tc.restartsInTurn {
				r.restarts()
				r.says("turn-1")
				unchanged("after a start of the daemon in the turn")
			}
			r.endsTurn("turn-1")
			unchanged("after the end of the turn")
			r.restarts()
			r.says("")
			unchanged("after a start of the daemon that finds the agent at rest")
			if repeated := len(r.sent) > 1; repeated != tc.wantRepeatedKey {
				t.Fatalf("the daemon sent %+v, want a message after its start only for a task that the agent has not read", r.sent)
			}
		})
	}
}

// TestTheNextTaskOfAnOpenTurnHoldsThePodUntilTheTurnEnds: the agent can begin its next task in the turn in which it hears
// of it. So a project release sees an unfinished task in that turn, which its bound does not cut, and after the turn it waits
// for no task that the agent left alone.
func TestTheNextTaskOfAnOpenTurnHoldsThePodUntilTheTurnEnds(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, true)
	r.startsTurn("turn-1")
	process := r.machine.Claim()
	release := &projectReleaser{project: r.rig.project, dispatchProject: "LEGION", store: releasingStore{r.st}, machines: r.rig.sup,
		agentRuns: r.runs, taskEnds: r.w.taskEnds, log: quietLogger()}
	holds := func() bool { return len(release.holds(t.Context(), custodyTestIssue).tasks) > 0 }
	r.looks()
	if !holds() {
		t.Fatal("a project release sees no unfinished task while the agent works on its first")
	}
	r.firstReported(report.Accepted)
	r.looks()
	if holds() {
		t.Fatal("a project release still waits for the reported task")
	}
	r.nextBecomesCurrent(nil)
	r.looks()
	r.wantNextBound("in the turn in which it became current", process)
	testwait.Eventually(t, "a project release to see the task that the agent can have begun as unfinished", holds)
	r.endsTurn("turn-1")
	r.looks()
	if holds() {
		t.Fatal("after the turn a project release waits for a task that the agent did not begin")
	}
}

// TestTheNextTaskWaitsForTheAcceptedReportOfTheTaskBeforeIt: the daemon binds no second task to an agent whose task has
// no accepted report, in its turn and after it.
func TestTheNextTaskWaitsForTheAcceptedReportOfTheTaskBeforeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		left func(*turnTaskRig)
	}{
		{name: "no report", left: func(*turnTaskRig) {}},
		{name: "a report that was returned", left: func(r *turnTaskRig) { r.firstReported(report.Returned) }},
		{name: "a declared wait", left: func(r *turnTaskRig) {
			held := report.TaskWait{ID: turnTaskWait, Task: turnTaskFirst, Attempt: turnTaskFirstAttempt, Launch: r.first.Launch, Session: r.first.Session,
				WaitingOn: "the merge queue", WakeAt: time.Now().Add(time.Hour), DeclaredAt: time.Now(), Current: true}
			r.board.change(func(shown *dispatch.WorkflowSnapshot) {
				shown.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: turnTaskWait, Current: true, TaskWait: &held}}}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, claim.RoleImplementer, true)
			r.startsTurn("turn-1")
			process, calls := r.machine.Claim(), r.processCalls()
			tc.left(r)
			r.nextBecomesCurrent(nil)
			r.looks()
			r.wantNextUntouched("in the turn", process, calls)
			r.endsTurn("turn-1")
			r.looks()
			r.wantNextUntouched("after the turn", process, calls)
			if len(r.board.endedWaits) != 0 {
				t.Fatalf("the daemon ended the wait of the agent with %v", r.board.endedWaits)
			}
			r.board.change(func(shown *dispatch.WorkflowSnapshot) { shown.People = nil })
			r.firstReported(report.Accepted)
			r.looks()
			r.wantNextBound("after the accepted report", process)
			r.noticesGo()
			r.wantOneNotice("after the accepted report", process.Session)
		})
	}
}

// TestAMergersNextTaskWaitsForTheDesignGate: while a version of the spec waits for its approval, a merger is given no next
// task, in its turn and after it.
func TestAMergersNextTaskWaitsForTheDesignGate(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleMerger, true)
	r.startsTurn("turn-1")
	process, calls := r.machine.Claim(), r.processCalls()
	r.firstReported(report.Accepted)
	r.designGate(nil)
	r.nextBecomesCurrent(nil)
	look := func() {
		t.Helper()
		if err := r.w.readAffectedTaskIssue(t.Context(), custodyTestIssue); err != nil && !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("look at the issue with a closed gate: %v", err)
		}
	}
	look()
	r.wantNextUntouched("in the turn", process, calls)
	r.endsTurn("turn-1")
	look()
	r.wantNextUntouched("after the turn", process, calls)
	r.designGate(new(1))
	r.looks()
	r.wantNextBound("after the approval", process)
	r.noticesGo()
	r.wantOneNotice("after the approval", process.Session)
}

// TestATypedTaskStillWaitsForTheEndOfTheTurn: an agent that the daemon types its tasks to gets the next one when its turn
// ends.
func TestATypedTaskStillWaitsForTheEndOfTheTurn(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, false)
	r.startsTurn("turn-1")
	process, calls := r.machine.Claim(), r.processCalls()
	r.firstReported(report.Accepted)
	r.nextBecomesCurrent(nil)
	r.looks()
	r.wantNextUntouched("in the turn", process, calls)
	if prompts := r.conn.Prompts(); len(prompts) != 1 {
		t.Fatalf("the daemon typed %+v, want nothing in the turn after the first task", prompts)
	}
	r.endsTurn("turn-1")
	testwait.Eventually(t, "the daemon to type the task after the turn", func() bool { return len(r.conn.Prompts()) > 1 })
	launch, prompts := r.next(), r.conn.Prompts()
	if launch.Session != process.Session || launch.ProcessGeneration != process.Generation || len(prompts) != 2 || prompts[1].DeliveryID != launch.BindingID {
		t.Fatalf("after the turn the launch is %+v and the daemon typed %+v, want the task typed once to the same session", launch, prompts)
	}
	r.noticesGo()
	if len(r.sent) != 0 {
		t.Fatalf("the agent of a typed task was also sent %+v", r.sent)
	}
}

// TestANextTaskThatNeedsAnotherProcessWaitsForTheEndOfTheTurn: a task that the running process cannot do binds nothing and
// ends nothing in the turn. After the turn the daemon ends that process and starts one for the task, as for each agent at rest.
func TestANextTaskThatNeedsAnotherProcessWaitsForTheEndOfTheTurn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		needs func(*dispatch.WorkflowSnapshot, *dispatch.WorkflowTask)
	}{
		{name: "another repository", needs: func(_ *dispatch.WorkflowSnapshot, task *dispatch.WorkflowTask) { task.Repository = "acme/gadgets" }},
		{name: "another checkout of the repository", needs: func(_ *dispatch.WorkflowSnapshot, task *dispatch.WorkflowTask) { task.Workspace = new("worktree") }},
		{name: "another model", needs: func(_ *dispatch.WorkflowSnapshot, task *dispatch.WorkflowTask) { task.Model = "another-model" }},
		{name: "the commit of a pull request to review", needs: func(shown *dispatch.WorkflowSnapshot, task *dispatch.WorkflowTask) {
			task.Type, task.PullRequest = "review", 7
			shown.PullRequests = []dispatch.WorkflowPull{{Repository: turnTaskRepository, Number: 7, Head: turnTaskHead, State: "open", Base: "main"}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, claim.RoleImplementer, true)
			r.startsTurn("turn-1")
			process, calls, starts := r.machine.Claim(), r.processCalls(), r.starts()
			r.firstReported(report.Accepted)
			r.nextBecomesCurrent(tc.needs)
			r.looks()
			r.wantNextUntouched("in the turn", process, calls)
			r.endsTurn("turn-1")
			testwait.Eventually(t, "a new process for the task after the turn", func() bool {
				launch, c := r.next(), r.machine.Claim()
				return c.Generation > process.Generation && launch.ProcessGeneration == c.Generation && launch.EndedAt == nil
			})
			if got := r.starts(); got != starts+1 {
				t.Fatalf("the daemon started %d processes for the task, want one", got-starts)
			}
			r.noticesGo()
			if len(r.sent) != 0 {
				t.Fatalf("before the new process has a session the daemon sent %+v", r.sent)
			}
		})
	}
}

// TestANextTaskWhoseAgentEndsWhileDispatchConfirmsStartsAgain: no launch stays bound to the process that ended. The task
// gets one new process, and its message goes to that one alone.
func TestANextTaskWhoseAgentEndsWhileDispatchConfirmsStartsAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		withText bool
	}{
		{name: "before the text of the task"},
		{name: "with the text of the task", withText: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, claim.RoleImplementer, true)
			r.startsTurn("turn-1")
			process, starts := r.machine.Claim(), r.starts()
			var died atomic.Bool
			r.board.answering = func(attempt string, sent report.Binding) {
				if attempt != custodyTestAttempt || (sent.TaskText != nil) != tc.withText || died.Swap(true) {
					return
				}
				r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
				if err := r.machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *process.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
					t.Errorf("the process ends while Dispatch confirms: %v", err)
				}
			}
			r.firstReported(report.Accepted)
			r.nextBecomesCurrent(nil)
			if err := r.w.readAffectedTaskIssue(t.Context(), custodyTestIssue); err != nil {
				t.Logf("the look in the turn: %v", err)
			}
			if !died.Load() {
				r.endsTurn("turn-1")
			}
			testwait.Eventually(t, "a new process for the task", func() bool {
				launch, c := r.next(), r.machine.Claim()
				return died.Load() && c.Generation > process.Generation && launch.ProcessGeneration == c.Generation && launch.EndedAt == nil
			})
			if got := r.starts(); got != starts+1 {
				t.Fatalf("the daemon started %d processes for the task, want one", got-starts)
			}
			dead, err := r.st.TaskProcessLaunches(t.Context(), r.worker, process.Generation)
			if err != nil {
				t.Fatal(err)
			}
			for _, launch := range dead {
				if launch.Task == turnTaskNext && launch.EndedAt == nil {
					t.Fatalf("the launch %+v is still open on the process that ended", launch)
				}
			}
			r.noticesGo()
			if len(r.sent) != 0 {
				t.Fatalf("before the new process has a session the daemon sent %+v", r.sent)
			}

			c := r.machine.Claim()
			r.registry.Ordered(r.worker, taskway.Run{Generation: c.Generation, PodUID: turnTaskPod})
			session := cmp.Or(c.Session, "ses-again")
			for _, ev := range []supervise.Event{
				supervise.RequestRegister{Claim: r.worker, Generation: c.Generation, Session: session,
					SessionFile: cmp.Or(c.SessionFile, "/sessions/again.jsonl"), PluginContract: api.DaemonAPIVersion()},
				supervise.RequestReady{Claim: r.worker, Generation: c.Generation, Session: session},
			} {
				if err := r.machine.Handle(t.Context(), ev); err != nil {
					t.Fatalf("%T: %v", ev, err)
				}
			}
			r.looks()
			r.wantNextBound("when the new process is ready", r.machine.Claim())
			r.noticesGo()
			r.wantOneNotice("when the new process is ready", session)
		})
	}
}

// TestAnAgentThatStartsAgainIsGivenItsTaskInItsFirstTurn: the program of an agent ends, and the first words of the next one
// order it to start its task. The daemon's look at the issue that the new program brings reads it only after that turn began,
// and it binds the task in the turn, so the agent's own read of the task is answered. A task of another agent, which starts
// in that turn, is never given to it. The end of the turn starts nothing for it and leaves its launch open.
func TestAnAgentThatStartsAgainIsGivenItsTaskInItsFirstTurn(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, true)
	ended, starts := r.machine.Claim(), r.starts()
	r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := r.machine.Handle(t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *ended.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatal(err)
	}
	r.looks()
	testwait.Eventually(t, "a new process for the task", func() bool { return r.starts() == starts+1 })
	c := r.machine.Claim()
	if c.Generation != ended.Generation+1 || c.Session != ended.Session {
		t.Fatalf("the claim is %+v, want the next process in the session %s", c, ended.Session)
	}
	reads, turns, looked := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	read, begins := sync.OnceFunc(func() { close(reads) }), sync.OnceFunc(func() { close(turns) })
	defer begins()
	r.board.change(func(*dispatch.WorkflowSnapshot) {
		r.board.reading = func() {
			read()
			<-turns
		}
	})
	go func() { looked <- r.w.readAffectedTaskIssue(t.Context(), custodyTestIssue) }()
	testwait.Receive(t, "a look at the issue before the first turn", reads)
	r.registry.Ordered(r.worker, taskway.Run{Generation: c.Generation, PodUID: turnTaskPod})
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: r.worker, Generation: c.Generation, Session: c.Session, SessionFile: c.SessionFile,
			PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: r.worker, Generation: c.Generation, Session: c.Session},
	} {
		if err := r.machine.Handle(t.Context(), ev); err != nil {
			t.Fatalf("%T: %v", ev, err)
		}
	}
	launch := func() store.SavedTaskLaunch {
		t.Helper()
		launch, _, err := r.st.LatestTaskLaunch(t.Context(), custodyTestIssue, turnTaskFirst, turnTaskFirstAttempt)
		if err != nil {
			t.Fatal(err)
		}
		return launch
	}
	if l := launch(); l.Launch != r.first.Launch+1 || l.ProcessGeneration != c.Generation || l.Session != "" {
		t.Fatalf("before the first turn the launch is %+v, want the next one on process %d, without a session", l, c.Generation)
	}

	r.says("turn-1")
	begins()
	if err := testwait.Receive(t, "the look to end in the first turn", looked); err != nil {
		t.Fatal(err)
	}
	want := r.first.Launch + 1
	wantBound := func(when string) {
		t.Helper()
		l := launch()
		if l.Launch != want || l.Session != c.Session || l.ProcessGeneration != c.Generation || l.EndedAt != nil {
			t.Fatalf("%s the task has the launch %+v, want launch %d open and bound to the session %s", when, l, want, c.Session)
		}
		if now := r.machine.Claim(); now.Generation != c.Generation || now.Session != c.Session {
			t.Fatalf("%s the claim is %+v, want the process %d in the session %s left alone", when, now, c.Generation, c.Session)
		}
	}
	if state := r.machine.Claim().State; state != supervise.StateWorking {
		t.Fatalf("the claim is %s, want it in its first turn", state)
	}
	wantBound("in the first turn")

	r.nextBecomesCurrent(func(_ *dispatch.WorkflowSnapshot, task *dispatch.WorkflowTask) {
		task.Agent, task.Role = string(claim.RoleTester), string(claim.RoleTester)
	})
	testwait.Eventually(t, "a process for the task of the other agent", func() bool {
		r.looks()
		return r.next().ProcessGeneration != 0
	})
	r.looks()
	if other := r.next(); other.Claim == r.worker || other.Session != "" {
		t.Fatalf("the task of the other agent has the launch %+v, want it on a claim of its own and without a session", other)
	}
	shown, err := r.board.WorkflowSnapshot(t.Context(), custodyTestIssue)
	if err != nil {
		t.Fatal(err)
	}
	for _, told := range shown.Attempts[1].Launches {
		if told.Session != "" {
			t.Fatalf("Dispatch was told of the other agent's launch %+v, want no session", told)
		}
	}
	wantBound("beside the task of the other agent")

	r.first = launch()
	r.endsTurn("turn-1")
	r.looks()
	wantBound("after the first turn")
}

// TestANextTaskWaitsForAStopThatFailsAndStartsAfterIt: the daemon still owes the agent a stop when its next task becomes
// current, and the stop fails two times. The task waits with the stop's row in the log, the architect is told once after ten
// minutes, and the task starts a new process once the stop goes through. The same holds where the task's launch
// is already saved.
func TestANextTaskWaitsForAStopThatFailsAndStartsAfterIt(t *testing.T) {
	t.Parallel()
	for name, saved := range map[string]bool{"before its launch is saved": false, "after its launch is saved": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newTurnTaskRig(t, claim.RoleImplementer, true)
			r.startsTurn("turn-1")
			r.firstReported(report.Accepted)
			r.endsTurn("turn-1")
			stop := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "step_stop", Tree: custodyTestIssue, Role: claim.RoleImplementer,
				Generation: 1, Reason: "the plan stopped the step"}, time.Now())
			records := record.NewStore()
			if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
				stop.ID, err = records.EnqueueID(ctx, tx, stop)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			var said bytes.Buffer
			now := time.Now()
			r.w.log, r.w.now = slog.New(slog.NewTextHandler(&said, nil)), func() time.Time { return now }
			due := now
			runner := &outbox{pool: r.st.Pool(), records: records, supervisor: r.rig.sup, trees: r.st, project: "legion", log: quietLogger(),
				now: func() time.Time { due = due.Add(time.Hour); return due }}
			process, starts := r.machine.Claim(), r.starts()
			r.nextBecomesCurrent(nil)
			if saved {
				if _, err := r.st.ReserveTaskLaunch(t.Context(), claim.TaskLaunch{Issue: custodyTestIssue, Task: turnTaskNext, Attempt: custodyTestAttempt, Launch: 1},
					r.first.TeamRun, r.worker); err != nil {
					t.Fatal(err)
				}
			}
			told := func() (notices int) {
				t.Helper()
				if err := r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = 'notice' and payload->>'reason' like '%does not start yet%' and payload->>'reason' like $1`,
					fmt.Sprintf("%%outbox row %d,%%", stop.ID)).Scan(&notices); err != nil {
					t.Fatal(err)
				}
				return notices
			}

			r.rig.rt.FailStop(errors.New("the pod gives no answer"))
			r.rig.rt.FailRelease(errors.New("the pod gives no answer"))
			for try := 1; try <= 2; try++ {
				if err := runner.runRow(t.Context(), stop); err != nil {
					t.Fatal(err)
				}
				before := len(said.String())
				r.looks()
				if launch := r.next(); r.starts() != starts || r.board.confirmations(custodyTestAttempt) != 0 || launch.ProcessGeneration != 0 {
					t.Fatalf("after the stop failed %d times, the next task has the launch %d of process %d, %d confirmations and %d new starts, want it to wait",
						try, launch.Launch, launch.ProcessGeneration, r.board.confirmations(custodyTestAttempt), r.starts()-starts)
				}
				if line := said.String()[before:]; !strings.Contains(line, fmt.Sprintf("outbox row %d,", stop.ID)) || !strings.Contains(line, fmt.Sprintf("tried %d times", try)) {
					t.Fatalf("after the stop failed %d times, the daemon said %q, want it to name the row %d and its tries", try, line, stop.ID)
				}
				if told() != 0 {
					t.Fatalf("the architect was told after %d tries within ten minutes, want it told later", try)
				}
			}
			now = now.Add(owedStopNoticeAfter + time.Minute)
			r.looks()
			r.looks()
			if got := told(); got != 1 {
				t.Fatalf("the architect was told %d times of the stop that the task waits for, want once", got)
			}

			r.rig.rt.FailStop(nil)
			r.rig.rt.FailRelease(nil)
			if err := runner.runRow(t.Context(), stop); err != nil {
				t.Fatal(err)
			}
			if c := r.machine.Claim(); !c.RunsNothing() {
				t.Fatalf("after the stop went through, the claim is %+v, want no process", c)
			}
			r.looks()
			c := r.machine.Claim()
			if launch := r.next(); r.starts() != starts+1 || c.Generation <= process.Generation || launch.ProcessGeneration != c.Generation || c.LastStart() <= stop.ID {
				t.Fatalf("after the stop, the next task has the launch %+v on the claim %+v with %d new starts, want one new process with a number after the stop's %d",
					launch, c, r.starts()-starts, stop.ID)
			}
		})
	}
}

// TestAPersonsStopWhileDispatchConfirmsTheNextTaskHolds: a person stops the agent in the moment in which Dispatch confirms
// its next task. Nothing starts again, and the agent is sent no task.
func TestAPersonsStopWhileDispatchConfirmsTheNextTaskHolds(t *testing.T) {
	t.Parallel()
	r := newTurnTaskRig(t, claim.RoleImplementer, true)
	r.startsTurn("turn-1")
	starts := r.starts()
	var stopped atomic.Bool
	r.board.answering = func(attempt string, _ report.Binding) {
		if attempt != custodyTestAttempt || stopped.Swap(true) {
			return
		}
		if err := r.machine.Handle(t.Context(), supervise.RequestStop{Claim: r.worker, By: supervise.AskedByOperator, Asked: true}); err != nil {
			t.Errorf("a person stops the agent: %v", err)
		}
	}
	r.firstReported(report.Accepted)
	r.nextBecomesCurrent(nil)
	look := func() {
		if err := r.w.readAffectedTaskIssue(t.Context(), custodyTestIssue); err != nil {
			t.Logf("a look at the issue: %v", err)
		}
	}
	look()
	if !stopped.Load() {
		r.endsTurn("turn-1")
	}
	for range 3 {
		look()
		r.noticesGo()
	}
	if c := r.machine.Claim(); !stopped.Load() || !c.StopHolds() || r.starts() != starts || len(r.sent) != 0 {
		t.Fatalf("after the stop the claim is %+v with %d new starts and the messages %+v, want the stop to hold", c, r.starts()-starts, r.sent)
	}
}
