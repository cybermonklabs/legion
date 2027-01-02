package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const newsModelLatest = 40

const (
	newsModelClears    = 3
	newsModelHandovers = 2
)

func reviewerStarts(row pathRow) bool { return startsOf(row, pathChild, claim.RoleReviewer) }

func rootArchitectStarts(row pathRow) bool { return startsOf(row, pathRoot, claim.RoleArchitect) }

func startsOf(row pathRow, issue string, role claim.Role) bool {
	request, ok := row.payload.(record.SuperviseRequest)
	return ok && row.issue == issue && request.Op == "start" && request.Role == role
}

func (m *newsModel) enabled() []string {
	var ops []string
	add := func(name string, times int) {
		for range times {
			ops = append(ops, name)
		}
	}
	add("tick", 1)
	add("close-and-reopen", 1)
	add("restart", 1)
	held := m.r.observe()
	reconciles, starts := slices.ContainsFunc(held, ofKind(record.OutboxKindDesignChanges)), slices.ContainsFunc(held, reviewerStarts)
	if reconciles {
		add("reconcile", 6)
	} else if m.stepRecord().took == newsModelUnknown {
		add("tick", 2)
	}
	if starts {
		add("starts", 6)
	}
	if slices.ContainsFunc(held, rootArchitectStarts) {
		add("architect-starts", 3)
	}
	waits := false
	for name, a := range map[string]*newsModelAgent{"reviewer": m.reviewer, "tester": m.tester, "architect": m.architect} {
		if a.machine == nil || supervise.IsGone(a.machine.Claim().State) || !slices.ContainsFunc(held, wordsFor(m.t, a.row.issue, a.role)) {
			continue
		}
		waits = true
		add(name+"-hears", 4)
		if len(a.written) == 0 {
			add(name+"-loses-a-message", 2)
		}
	}
	slices.Sort(ops)
	if m.latest < newsModelLatest {
		times := 1
		if waits || !reconciles && !starts {
			times = 3
		}
		add("approve-changed", times)
		add("approve-ask-only", times)
	}
	if m.clears < newsModelClears {
		add("reenter", 1)
		add("readmit", 1)
	}
	if m.handovers < newsModelHandovers && m.latest+2 <= newsModelLatest {
		add("handover", 2)
		add("handover-untold", 1)
	}
	if a := m.architect; len(m.waiting(a)) == 0 && (a.machine == nil || !supervise.IsGone(a.machine.Claim().State)) {
		add("root-task", 1)
		if m.entry == 0 {
			add("root-task", 2)
		}
	}
	if a := m.architect; m.architectFaults && a.machine != nil {
		switch state := a.machine.Claim().State; {
		case state == supervise.StateFailed:
			add("architect-retry", 2)
		case !supervise.IsGone(state):
			add("architect-fails", 1)
		}
	}
	return ops
}

func (m *newsModel) do(name string) {
	m.t.Helper()
	switch name {
	case "approve-changed", "approve-ask-only":
		m.approve(name == "approve-ask-only")
	case "close-and-reopen":
		m.r.dispatchEvent(intake.DispatchArtifactChangesRequested, m.latest)
		m.r.dispatchEvent(intake.DispatchArtifactApproved, m.latest)
		m.opened()
	case "reconcile":
		m.reconcile()
	case "tick":
		m.ticks++
		applyFact(m.t, m.r.pool, "controller", fmt.Sprintf("tick-%d", m.ticks), intake.ControllerTick{}, m.r.engine, m.r.admission)
	case "starts":
		m.r.later(time.Hour)
		m.startReviewer()
	case "architect-starts":
		m.r.later(time.Hour)
		m.startArchitect()
	case "reviewer-hears":
		m.hears(m.reviewer)
	case "tester-hears":
		m.hears(m.tester)
	case "architect-hears":
		m.hears(m.architect)
	case "reviewer-loses-a-message":
		m.losesAMessage(m.reviewer)
	case "tester-loses-a-message":
		m.losesAMessage(m.tester)
	case "architect-loses-a-message":
		m.losesAMessage(m.architect)
	case "reenter":
		m.clears++
		m.reenter()
	case "readmit":
		m.clears++
		m.readmit()
	case "handover", "handover-untold":
		m.handover(name == "handover")
	case "restart":
		m.restart()
	case "root-task":
		m.rootTask()
	case "architect-fails":
		m.architectFails()
	case "architect-retry":
		m.architectRetry()
	default:
		m.fail("no step %q", name)
	}
	m.wait()
}

func (m *newsModel) wait() {
	for _, a := range m.agents() {
		if a.machine != nil {
			m.settle(a)
		}
	}
}

func (m *newsModel) settle(a *newsModelAgent) {
	m.t.Helper()
	testwait.Returns(m.t, fmt.Sprintf("the %s's machine's decisions in flight to end (seed %d, step %d)", a.name, m.seed, m.step), a.machine.Wait)
}

func (m *newsModel) approve(decisionOnly bool) {
	m.t.Helper()
	m.latest++
	m.decisionOnly[m.latest] = decisionOnly
	m.r.dispatchEvent(intake.DispatchArtifactVersion, m.latest)
	m.r.dispatchEvent(intake.DispatchArtifactApproved, m.latest)
	m.opened()
}

func (m *newsModel) handle(a *newsModelAgent, ev supervise.Event) {
	m.t.Helper()
	if err := a.machine.Handle(m.r.ctx, ev); err != nil {
		m.fail("handle %T for the %s: %v", ev, a.name, err)
	}
	m.settle(a)
}

func refuseSends(sent *string) func(context.Context, notify.Message) error {
	return func(_ context.Context, message notify.Message) error {
		*sent = message.Text
		return errNewsModelSend
	}
}

func (m *newsModel) reconcile() {
	m.t.Helper()
	m.r.later(time.Hour)
	looks := len(m.r.run(ofKind(record.OutboxKindDesignChanges)))
	m.looks += looks
	if looks == 0 {
		return
	}
	m.settled(m.stepRecord())
	m.settled(m.root.record(""))
}

// settled is what a look does to the record of a reader: a version that the record does not know is read from the review
// history, and approvals that changed no work are taken without a word.
func (m *newsModel) settled(rec *newsModelRecord) {
	if rec.took == newsModelUnknown {
		rec.took = m.latest - 1
	}
	if rec.told[rec.openSeq] && m.workUnchanged(rec.took, m.latest) {
		rec.took = m.latest
	}
}

func (m *newsModel) clear(row *newsModelRow) {
	for _, rec := range row.records {
		rec.written, rec.took, rec.told = false, newsModelUnknown, map[int]bool{}
	}
}

func (m *newsModel) entered(agent claim.Agent, took int) {
	rec := m.child.record(agent)
	rec.written, rec.took = true, took
}

func (m *newsModel) reenterChild(holder claim.Role) {
	m.t.Helper()
	if child := readIssue(m.t, m.r.pool, pathChild); child.DispatchStatus != child.Status {
		m.r.statusEvent(pathChild, child.Status)
	}
	m.r.reenter(pathChild)
	m.childGen++
	m.clear(m.child)
	for range 3 {
		child := readIssue(m.t, m.r.pool, pathChild)
		if child.Phase == phase.Admitted {
			m.fail("%s stands at admitted after its re-entry under an open gate, want its first phase started", pathChild)
		}
		if step, ok := child.FirstOpenStep(); ok && step.Role == holder {
			break
		}
		m.r.complete(pathChild)
	}
	child := readIssue(m.t, m.r.pool, pathChild)
	if step, ok := child.FirstOpenStep(); !ok || step.Role != holder || child.Generation != m.childGen {
		m.fail("%s stands in %s (running %+v) at generation %d after its next run's phases were completed, want %s holding it at generation %d",
			pathChild, child.Phase, child.Running, child.Generation, holder, m.childGen)
	}
	m.entered(claim.Agent(claim.RoleTester), m.latest)
	if holder == claim.RoleReviewer {
		m.entered(claim.Agent(claim.RoleReviewer), m.latest)
	}
}

func (m *newsModel) reenter() {
	m.t.Helper()
	m.reenterChild(claim.RoleReviewer)
	m.startReviewer()
	m.markOpenings(m.child)
}

func (m *newsModel) startReviewer() {
	m.t.Helper()
	m.r.run(reviewerStarts)
	m.settle(m.reviewer)
}

// startArchitect runs the starts of the root's architect, and lets the session of its first one say that it is ready.
func (m *newsModel) startArchitect() {
	m.t.Helper()
	m.r.run(rootArchitectStarts)
	a := m.architect
	if a.machine == nil {
		if _, started := m.r.sup.Machine(a.token); !started {
			return
		}
		a.machine, _ = m.r.connect(pathRoot, claim.RoleArchitect)
	}
	m.settle(a)
}

// handover lets the child's tester finish its step, and its reviewer take it over: the reviewer's record starts from
// what the tester's says, whether the tester heard the news of its start or not.
func (m *newsModel) handover(hears bool) {
	m.t.Helper()
	m.handovers++
	m.reenterChild(claim.RoleTester)
	m.markOpenings(m.child)
	m.approve(false)
	m.reconcile()
	tester := m.tester
	if ran := m.r.run(startOf(pathChild, claim.RoleTester, false)); len(ran) == 0 {
		m.fail("no start of %s's tester ran after its run reached testing", pathChild)
	}
	if tester.machine == nil {
		tester.machine, _ = m.r.connect(pathChild, claim.RoleTester)
	}
	m.settle(tester)
	took := m.child.record(claim.Agent(claim.RoleTester))
	if hears {
		if m.hears(tester); took.took != m.latest {
			m.fail("the tester took version %d, want version %d told by the message of its start: the hand-over's own premise", took.took, m.latest)
		}
	}
	m.r.complete(pathChild)
	if child := readIssue(m.t, m.r.pool, pathChild); child.Phase != phase.Reviewing {
		m.fail("%s stands in %s after its tester completed, want reviewing", pathChild, child.Phase)
	}
	reviewer := claim.Agent(claim.RoleReviewer)
	m.entered(reviewer, took.took)
	fresh := m.child.record(reviewer)
	fresh.openSeq = m.toldRows()[record.ToldKey{Issue: pathChild, Audience: record.AudienceHolder, Agent: reviewer}].Opening
	fresh.told[fresh.openSeq] = took.told[took.openSeq]
	m.approve(false)
	m.reconcile()
	m.startReviewer()
}

// readmit closes the tree and takes it up again. It gives how many launches of the running step's task the read of the
// child's tasks confirmed.
func (m *newsModel) readmit() int32 {
	m.t.Helper()
	before := readIssue(m.t, m.r.pool, pathRoot)
	m.r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(m.t, m.r.pool, pathRoot)
	asked := m.readsOf(pathChild)
	m.r.statusEvent(pathRoot, "todo")
	if root := readIssue(m.t, m.r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		m.fail("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	m.rootGen++
	m.clear(m.child)
	child := readIssue(m.t, m.r.pool, pathChild)
	if child == nil || len(child.Running) == 0 {
		m.fail("%s runs no step after the re-admission of its tree, want the step it held before: %+v", pathChild, child)
	}
	if reads := m.readsOf(pathChild) - asked; reads != 1 {
		m.fail("the re-admission of %s asked %d reads of %s's tasks, want the one from which its running step starts again", pathRoot, reads, pathChild)
	}
	confirmed := m.relaunch(child.Running[0])
	m.clear(m.root)
	m.root.record("").took = m.latest
	m.r.marks++
	applyFact(m.t, m.r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, m.r.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: m.latest, ApprovedVersion: m.latest, ApprovedMark: record.EventMark{Seq: m.r.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, m.r.engine, m.r.admission)
	m.opened()
	m.markOpenings(m.rows()...)
	m.startReviewer()
	return confirmed
}

func (m *newsModel) relaunch(step record.RunningStep) int32 {
	m.t.Helper()
	token := mustClaimToken(m.t, pathChild, step.Role)
	held, err := m.store().TaskClaimLaunches(m.r.ctx, token)
	if err != nil || len(held) != 1 {
		m.fail("%s's %s holds the task launches %+v (%v), want the one its task workflow gave it", pathChild, step.Role, held, err)
	}
	launch := held[0]
	attempt := dispatch.WorkflowAttempt{ID: launch.Attempt, TaskKey: launch.Task, TeamRun: launch.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: launch.Task, Role: string(step.Role), Agent: string(step.RunsAsAgent)}}
	snapshot := dispatch.WorkflowSnapshot{Issue: pathChild, Project: "LEGION", Open: true, Status: "in_progress",
		Attempts: []dispatch.WorkflowAttempt{attempt}}
	board := newsModelBoard{confirmed: &atomic.Int32{}}
	var worker *newsModelAgent
	for _, a := range m.child.agents {
		if a.role == step.Role && a.machine != nil {
			worker = a
		}
	}
	if worker == nil {
		m.fail("%s's %s has no machine at the re-admission of its tree, want the one that ran its step", pathChild, step.Role)
	}
	m.settle(worker)
	before := worker.machine.Claim()
	if launch.ProcessGeneration == 0 && before.Locator != nil && before.ProcessEndedAt().IsZero() {
		if err := errors.Join(m.store().BindTaskProcess(m.r.ctx, launch, before.Generation),
			m.store().RecordTaskSession(m.r.ctx, launch, before.Session)); err != nil {
			m.fail("bind %s's %s to its running process: %v", pathChild, step.Role, err)
		}
	}
	board.placement = report.Placement{Workspace: "issue", PlaceKey: pathChild}
	if before.WorkingRepository != nil {
		board.placement.Repository = before.WorkingRepository.StringOrEmpty()
	}
	placement := board.placement
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Session: before.Session, Placement: &placement}}
	records := m.agentRecords()
	m.relaunches++
	slot := dispatch.WorkflowTaskSlot{Key: launch.Task, TeamRun: launch.TeamRun, Attempt: launch.Attempt, LaunchReady: true,
		ReadinessRevision: m.relaunches}
	if err := m.taskRuntime(board).launchSelectedTask(m.r.ctx, snapshot, slot); err != nil {
		m.fail("relaunch %s's %s from the read of its tasks: %v", pathChild, step.Role, err)
	}
	m.settle(worker)
	if wrote := m.agentRecords(); !slices.Equal(wrote, records) {
		m.fail("the relaunch of %s's %s from the read of its tasks left the records of the agents %v, where it found %v: only the entry of a step writes them",
			pathChild, step.Role, wrote, records)
	}
	return board.confirmed.Load()
}

func (m *newsModel) agentRecords() []string {
	m.t.Helper()
	var agents []string
	m.r.inTx(func(tx pgx.Tx) error {
		rows, err := tx.Query(m.r.ctx, `select agent from design_news_told where issue = $1 and audience = 'holder' and agent <> '' order by agent`, pathChild)
		if err != nil {
			return err
		}
		agents, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	return agents
}

type newsModelBoard struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	confirmed *atomic.Int32
	placement report.Placement
}

func (b newsModelBoard) ConfirmTaskLaunch(_ context.Context, _, _ string, _ uint64, binding report.Binding) (report.Confirmation, error) {
	b.confirmed.Add(1)
	placement := b.placement
	return report.Confirmation{Placement: &placement, TaskText: boundTaskText(binding)}, nil
}

// taskRuntime is the daemon's task workflow over the model's records, claims and outbox, with board standing
// for Dispatch.
func (m *newsModel) taskRuntime(board newsModelBoard) *workflowRuntime {
	return &workflowRuntime{pool: m.r.pool, bootStore: m.store(), dispatch: board, dispatchProject: "LEGION",
		projectID: "legion", outbox: m.r.runner, records: m.r.records, engine: m.r.engine, log: quietLogger(), now: time.Now}
}

func (m *newsModel) store() *store.Store {
	m.t.Helper()
	st, ok := m.r.sup.deps.Store.(*store.Store)
	if !ok {
		m.fail("the rig's claim store is %T, want the daemon's", m.r.sup.deps.Store)
	}
	return st
}

func (m *newsModel) taskRead(key string) {
	m.readsMu.Lock()
	defer m.readsMu.Unlock()
	m.reads[key]++
}

func (m *newsModel) readsOf(key string) int {
	m.readsMu.Lock()
	defer m.readsMu.Unlock()
	return m.reads[key]
}

// rootTask gives the root's architect a task of a later entry.
func (m *newsModel) rootTask() {
	m.t.Helper()
	m.entry = max(m.entry, rolePhaseRow(m.t, m.r.pool, pathRoot, claim.RoleArchitect).Entry) + 1
	task := fmt.Sprintf("Take up entry %d of the tree.", m.entry)
	m.r.architectRow(m.entry, task)
	m.r.inTx(func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(pathRoot, record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: claim.RoleArchitect,
			Generation: m.rootGen, Entry: m.entry, Task: task}, time.Now().UTC())
		if err != nil {
			return err
		}
		return m.r.records.Enqueue(m.r.ctx, tx, row)
	})
	m.r.later(time.Hour)
	if m.startArchitect(); m.architect.machine == nil {
		m.fail("the start of entry %d of the root's architect created no claim", m.entry)
	}
}

func (m *newsModel) opened() {
	m.t.Helper()
	m.r.run(ofKind(record.OutboxKindRoleMessage))
	told := m.toldRows()
	reached := m.stepRecord()
	for _, row := range m.rows() {
		for _, rec := range row.records {
			rec.openSeq = told[record.ToldKey{Issue: row.issue, Audience: row.audience, Agent: rec.agent}].Opening
			if row == m.child && rec != reached {
				rec.told[rec.openSeq] = true
			}
		}
		for _, a := range row.agents {
			messages := m.r.publishedTo(a.token)
			for _, message := range messages[a.messages:] {
				if strings.HasPrefix(message, "The design gate of "+pathRoot+" opened") {
					rec := a.reads()
					rec.told[rec.openSeq] = true
				}
			}
			a.messages = len(messages)
		}
	}
}

func (m *newsModel) restart() {
	m.t.Helper()
	m.r.restartDaemon()
	for _, a := range m.agents() {
		if a.machine == nil {
			continue
		}
		a.machine, _ = m.r.reconnect(a.row.issue, a.role, false)
		if !supervise.IsGone(a.machine.Claim().State) {
			m.r.hello(a.machine)
		}
	}
}

// architectFails fails the root's architect: its session name belongs to another claim.
func (m *newsModel) architectFails() {
	m.t.Helper()
	a := m.architect
	m.handle(a, supervise.SessionConflict{Claim: a.token, Reason: "the session name is another claim's"})
	if held := a.machine.Claim(); held.State != supervise.StateFailed {
		m.fail("the root's architect is %s (%q) after the conflict of its session, want it failed", held.State, held.Failure)
	}
}

// architectRetry is a person's retry of the failed root's architect: its new session answers and says that it is ready.
func (m *newsModel) architectRetry() {
	m.t.Helper()
	a := m.architect
	m.r.sup.deps.Clock.(*hourClock).pass(2 * time.Hour)
	m.handle(a, supervise.RequestAskedRetry{Claim: a.token, By: supervise.AskedByOperator})
	a.machine, _ = m.r.connect(pathRoot, claim.RoleArchitect)
	m.settle(a)
	launch := a.machine.Claim().Generation
	applyFact(m.t, m.r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", a.token, launch),
		intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, m.r.engine, m.r.admission)
	m.settle(a)
	if held := a.machine.Claim(); supervise.IsGone(held.State) {
		m.fail("the root's architect is %s after a person's retry, want it running", held.State)
	}
}
