package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const newsModelLatest = 40

func (m *newsModel) enabled() []string {
	rev, tester := m.reviewer, m.tester
	var ops []string
	add := func(name string, times int) {
		for range times {
			ops = append(ops, name)
		}
	}
	add("tick", 1)
	add("close-and-reopen", 1)
	add("hello", 1)
	_, stored := m.storedClaims()
	lagging := m.lagging(rev, stored)
	if lagging {
		add("hello", 2)
	}
	held := m.r.observe()
	reconciles, starts := slices.ContainsFunc(held, ofKind(record.OutboxKindDesignChanges)), slices.ContainsFunc(held, reviewerStarts)
	if reconciles {
		add("reconcile", 6)
	}
	if starts {
		add("starts", 6)
	}
	if !reconciles && rev.reads().base == newsModelUnknown {
		add("tick", 2)
	}
	prompt := rev.turn
	if prompt == "" {
		prompt = rev.next
	}
	p := m.child.prompts[prompt]
	tells := p != nil && p.run == m.child.run && p.tells()
	window := tester.turn != "" && m.handovers == 1 && !m.reviewed
	stale := false
	if tp := m.child.prompts[tester.turn]; tester.turn != "" && m.handovers == newsModelHandovers && tp != nil {
		stale = tp.run != m.child.run
	}
	passed := func(row *newsModelRow, id string) bool {
		q := row.prompts[id]
		if id == "" || q == nil {
			return false
		}
		rec := row.record(q.record)
		return q.run == row.run && q.opening != newsModelNoOpening && q.opening != rec.openSeq && !rec.told[rec.openSeq]
	}
	architectOpening := false
	if ap := m.root.prompts[m.architect.turn]; m.architect.turn != "" && ap != nil {
		architectOpening = ap.opening != newsModelNoOpening
	}
	if m.latest < newsModelLatest {
		switch {
		case window:
			add("approve-changed", 1)
			add("approve-ask-only", 1)
		case stale:
			add("approve-changed", 6)
			add("approve-ask-only", 6)
		case architectOpening, prompt != "" && tells && rev.reads().base != newsModelUnknown, prompt == "" && !reconciles && !starts:
			add("approve-changed", 3)
			add("approve-ask-only", 3)
		default:
			add("approve-changed", 1)
			add("approve-ask-only", 1)
		}
	}
	if rev.next != "" && rev.turn == "" {
		add("turn-start", 6)
		if window {
			add("turn-start", 6)
		}
	}
	if rev.turn != "" {
		switch {
		case window:
			add("result", 12)
		case passed(m.child, rev.turn):
			add("result", 9)
			add("provider-error", 3)
		case tells:
			add("result", 3)
			add("provider-error", 3)
		default:
			add("result", 6)
			add("provider-error", 1)
		}
		if pending := rev.machine.Claim().Pending; pending != nil && pending.TaskLaunch == nil && !pending.ConfirmedAt.IsZero() && !window {
			add("supersede", 1)
		}
	}
	if prompt == "" && m.architect.turn == "" {
		add("restart", 1)
	}
	if m.clock.armedLadder() {
		add("ladder", 4)
	}
	if m.claims.armed() == 0 && !lagging && !window {
		add("fail-writes", 1)
	}
	switch {
	case tester.turn != "" && m.handovers == 1:
	case m.handoverClearDue():
		add("reenter", 4)
		add("readmit", 4)
	case m.clears >= newsModelClears || prompt == "":
	default:
		add("reenter", 1)
		add("readmit", 1)
		if p != nil && p.run == m.child.run && !m.decisionOnly[m.latest] &&
			slices.ContainsFunc(p.pairs, func(l newsModelLink) bool { return l.to == m.latest }) {
			add("readmit", 3)
		}
	}
	if m.handovers < newsModelHandovers && rev.turn == "" && tester.turn == "" && m.latest+2 <= newsModelLatest {
		add("handover", 6)
	}
	if tester.turn != "" && m.handovers == 1 && m.reviewed {
		add("tester-provider-error", 6)
	}
	if m.rootTaskEnabled() {
		add("root-task", 1)
		if m.entry == 0 {
			add("root-task", 2)
		}
	}
	if m.architect.turn != "" {
		switch {
		case passed(m.root, m.architect.turn):
			add("root-task-result", 8)
		case architectOpening:
			add("root-task-result", 1)
		default:
			add("root-task-result", 2)
		}
	}
	if a := m.architect; m.architectFaults && a.machine != nil {
		switch architect := a.machine.Claim(); {
		case architect.State == supervise.StateFailed:
			add("architect-retry", 2)
		case a.turn == "" && a.next == "" && (architect.Pending == nil || !architect.Pending.ConfirmedAt.IsZero()) &&
			!supervise.IsGone(architect.State):
			add("architect-fails", 1)
		}
		if a.next != "" && a.turn == "" {
			add("architect-turn-start", 4)
		}
		if slices.ContainsFunc(held, architectNewsStarts) {
			add("architect-starts", 3)
		}
	}
	return ops
}

func (m *newsModel) rootTaskEnabled() bool {
	m.t.Helper()
	a := m.architect
	if a.next != "" || a.turn != "" || a.machine != nil && supervise.IsGone(a.machine.Claim().State) {
		return false
	}
	row := m.r.toldOf(pathRoot, record.AudienceArchitect)
	took, known := row.Took(record.DesignStepSpec)
	if !known || took >= m.latest {
		return false
	}
	if !row.OpeningOwed {
		pair := record.VersionPair{ArtifactID: pathDoc, From: took, To: m.latest}
		var recorded map[record.VersionPair]record.DesignChanges
		m.r.inTx(func(tx pgx.Tx) error {
			var err error
			recorded, err = m.r.records.DesignChangesOf(m.r.ctx, tx, []record.VersionPair{pair})
			return err
		})
		if _, held := recorded[pair]; !held {
			return false
		}
	}
	hears, err := m.r.sup.deps.RootHears(m.r.ctx, supervise.Claim{Token: a.token, Tree: pathRoot, Issue: pathRoot}, supervise.Delivery{})
	if err != nil {
		m.fail("read whether %s hears its architect: %v", pathRoot, err)
	}
	return hears
}

func (m *newsModel) do(name string) {
	m.t.Helper()
	rev := m.reviewer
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
		m.entryStarts = true
		m.ticks++
		applyFact(m.t, m.r.pool, "controller", fmt.Sprintf("tick-%d", m.ticks), intake.ControllerTick{}, m.r.engine, m.r.admission)
	case "starts":
		m.entryStarts = true
		m.r.later(time.Hour)
		m.r.run(reviewerStarts)
	case "turn-start":
		m.handle(rev, supervise.StreamTurnStart{Claim: rev.token})
		rev.turn, rev.next = rev.next, ""
	case "result":
		m.result(rev)
	case "provider-error":
		m.providerError(rev)
	case "tester-provider-error":
		m.providerError(m.tester)
	case "ladder":
		m.clock.fireLadder()
	case "supersede":
		child := readIssue(m.t, m.r.pool, pathChild)
		m.superseding = fmt.Sprintf("model:%d", m.step)
		m.handle(rev, supervise.RequestDeliver{Claim: rev.token, ID: m.superseding, Task: "Review the change again.",
			Phase: child.Phase, Generation: child.Generation})
	case "reenter", "readmit":
		m.entryStarts = true
		if m.handoverClearDue() {
			m.handoverClear++
		} else {
			m.clears++
		}
		if name == "reenter" {
			m.reenter()
		} else {
			m.readmit()
		}
	case "handover":
		m.entryStarts = true
		m.handover()
	case "restart":
		m.restart()
	case "hello":
		m.handle(rev, supervise.StreamHello{Claim: rev.token, Generation: rev.machine.Claim().Generation})
	case "fail-writes":
		m.claims.refuse(2)
	case "root-task":
		m.rootTask()
	case "root-task-result":
		m.result(m.architect)
	case "architect-fails":
		m.architectFails()
	case "architect-retry":
		m.architectRetry()
	case "architect-turn-start":
		a := m.architect
		m.handle(a, supervise.StreamTurnStart{Claim: a.token})
		a.turn, a.next = a.next, ""
	case "architect-starts":
		m.r.later(time.Hour)
		m.r.run(architectNewsStarts)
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

func (m *newsModel) handoverClearDue() bool {
	tester := m.tester
	p := m.child.prompts[tester.turn]
	return tester.turn != "" && m.handovers == newsModelHandovers && m.handoverClear == 0 && p != nil && p.run == m.child.run
}

func (m *newsModel) handle(a *newsModelAgent, ev supervise.Event) {
	m.t.Helper()
	if err := a.machine.Handle(m.r.ctx, ev); err != nil && !errors.Is(err, errModelWrite) {
		m.fail("handle %T for the %s: %v", ev, a.name, err)
	}
	m.settle(a)
}

func (m *newsModel) result(a *newsModelAgent) {
	m.t.Helper()
	spent := m.claims.spentCount()
	ran := a.machine.Claim().Pending
	m.handle(a, supervise.StreamTurnEnd{Claim: a.token})
	m.handle(a, supervise.StreamPromptResult{Claim: a.token, DeliveryID: a.turn, AgentInvoked: true})
	if ran != nil && ran.TaskLaunch != nil && ran.ID == a.turn {
		m.reportTask(a, *ran.TaskLaunch)
	}
	a.took = append(a.took, a.turn)
	if p := a.row.prompts[a.turn]; p != nil && !a.superseded[a.turn] && p.tells() {
		a.ranAt[a.turn] = spent
	}
	if p := a.row.prompts[a.turn]; a == m.reviewer && m.handovers == 1 && m.tester.turn != "" && p != nil && p.run == a.row.run &&
		len(p.pairs) > 0 && !a.superseded[a.turn] {
		m.reviewed = true
	}
	a.turn = ""
}

// reportTask is the agent's report of the task its launch gave it, made in the turn that ran the launch's
// delivery under the report identity the launch's text names, and the daemon's next read of the issue's
// tasks, which holds that report's receipt. The claim keeps a launch's delivery until that read
// (settleTaskDelivery), and every other task waits behind it.
func (m *newsModel) reportTask(a *newsModelAgent, ran claim.TaskLaunch) {
	m.t.Helper()
	held, err := m.claims.Store.TaskClaimLaunches(m.r.ctx, a.token)
	if err != nil {
		m.fail("read the task launches of the %s: %v", a.name, err)
	}
	for _, launch := range held {
		if launch.TaskLaunch != ran {
			continue
		}
		receipt := report.Receipt{ID: fmt.Sprintf("model-report-%d", m.step), Issue: launch.Issue, Run: launch.Attempt, Launch: launch.Launch,
			Session: launch.Session, Status: report.Accepted}
		snapshot := dispatch.WorkflowSnapshot{Issue: launch.Issue, Project: "LEGION", Open: true, Status: "in_progress",
			Attempts: []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, TeamRun: launch.TeamRun, Current: true, Report: &receipt}}}
		if err := m.taskRuntime(newsModelBoard{confirmed: &atomic.Int32{}}).settleTaskDeliveries(m.r.ctx, snapshot); err != nil &&
			!errors.Is(err, errModelWrite) {
			m.fail("read the report of the %s's task %s: %v", a.name, launch.Task, err)
		}
		m.settle(a)
		if p := a.machine.Claim().Pending; p != nil && p.TaskLaunch != nil && *p.TaskLaunch == ran {
			m.fail("the %s holds the delivery of task launch %+v after the read of its task's report, want it dropped", a.name, ran)
		}
		return
	}
	m.fail("the %s ran task launch %+v, which the task path does not hold: %+v", a.name, ran, held)
}

func (m *newsModel) providerError(a *newsModelAgent) {
	m.t.Helper()
	m.handle(a, supervise.StreamTurnEnd{Claim: a.token})
	m.handle(a, supervise.StreamPromptResult{Claim: a.token, DeliveryID: a.turn, AgentInvoked: true,
		Error: "overloaded_error", HTTPStatus: 529})
	a.errored[a.turn] = true
	a.turn = ""
}

const (
	newsModelClears    = 3
	newsModelHandovers = 2
)

func reviewerStarts(row pathRow) bool {
	request, ok := row.payload.(record.SuperviseRequest)
	return ok && row.issue == pathChild && request.Op == "start" && request.Role == claim.RoleReviewer
}

func (m *newsModel) reconcile() {
	m.t.Helper()
	m.r.later(time.Hour)
	looks := len(m.r.run(ofKind(record.OutboxKindDesignChanges)))
	m.looks += looks
	if looks == 0 {
		return
	}
	m.drain()
	_, stored := m.storedClaims()
	m.settled(m.child, m.stepRecord(), stored)
	m.settled(m.root, m.root.record(""), stored)
}

func (m *newsModel) settled(row *newsModelRow, rec *newsModelRecord, stored map[claim.Token]*supervise.Delivery) {
	m.t.Helper()
	if rec.base == newsModelUnknown {
		rec.base = m.latest - 1
	}
	links, opens := m.standing(row, rec, stored)
	took, known := newsModelClosure(rec.base, append(slices.Clone(rec.final), links...))
	if !known || took >= m.latest || !m.workUnchanged(took, m.latest) || m.owesOpening(rec, opens) {
		return
	}
	rec.final = append(rec.final, newsModelLink{from: took, to: m.latest})
}

func (m *newsModel) clear(row *newsModelRow) {
	row.run++
	for _, rec := range row.records {
		rec.written, rec.base, rec.final, rec.inherited = false, newsModelUnknown, nil, nil
		rec.cleared, rec.told = map[int]bool{}, map[int]bool{}
	}
	for _, a := range row.agents {
		a.ranAt = map[string]int{}
	}
}

func (m *newsModel) entered(agent claim.Agent, base int) *newsModelRecord {
	rec := m.child.record(agent)
	rec.written, rec.base, rec.inherited = true, base, nil
	return rec
}

func (m *newsModel) reenterChild(holder claim.Role) {
	m.t.Helper()
	m.observe()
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

func (m *newsModel) handover() {
	m.t.Helper()
	m.handovers++
	m.reenterChild(claim.RoleTester)
	m.markOpenings(m.child)
	m.approve(false)
	m.reconcile()
	tester := m.tester
	tester.next = ""
	if ran := m.r.run(startOf(pathChild, claim.RoleTester, false)); len(ran) == 0 {
		m.fail("no start of %s's tester ran after its run reached testing", pathChild)
	}
	if tester.machine == nil {
		tester.machine, tester.conn = m.r.connect(pathChild, claim.RoleTester)
	}
	m.settle(tester)
	m.observeAgent(tester)
	if tester.next == "" && m.clock.armedLadder() {
		m.do("ladder")
		m.observeAgent(tester)
	}
	if p := m.child.prompts[tester.next]; p == nil || len(p.pairs) == 0 {
		sent := "nothing"
		if p != nil {
			sent = strconv.Quote(p.text)
		}
		m.fail("the tester was sent %s, want its phase task telling version %d: the hand-over's own premise", sent, m.latest)
	}
	m.handle(tester, supervise.StreamTurnStart{Claim: tester.token})
	tester.turn, tester.next = tester.next, ""
	m.r.complete(pathChild)
	child := readIssue(m.t, m.r.pool, pathChild)
	if child.Phase != phase.Reviewing {
		m.fail("%s stands in %s after its tester completed, want reviewing", pathChild, child.Phase)
	}
	m.drain()
	m.reviewerTakesTheTesters()
	m.approve(false)
	m.reconcile()
	m.startReviewer()
	m.reviewed = false
}

func (m *newsModel) reviewerTakesTheTesters() {
	m.t.Helper()
	_, stored := m.storedClaims()
	took := m.child.record(claim.Agent(claim.RoleTester))
	in := &newsModelInherited{told: !m.owesOpening(took, nil)}
	in.base, _ = newsModelClosure(took.base, took.final)
	for _, a := range m.child.agents {
		d := stored[a.token]
		if a.machine == nil || d == nil || d.ConfirmedAt.IsZero() || d.Ran || len(d.Carried) == 0 {
			continue
		}
		if links, opens := m.credits(m.child, took, d.Carried); len(links) > 0 || len(opens) > 0 {
			in.credits = append(in.credits, newsModelInheritedCredit{token: a.token, confirmedAt: d.ConfirmedAt, links: links, opens: opens})
		}
	}
	fresh := m.entered(claim.Agent(claim.RoleReviewer), newsModelUnknown)
	fresh.final = slices.Clone(took.final)
	fresh.openSeq = m.toldRows()[record.ToldKey{Issue: pathChild, Audience: record.AudienceHolder, Agent: fresh.agent}].Opening
	in.seq = fresh.openSeq
	fresh.inherited = in
	fresh.start()
	if len(in.credits) == 0 {
		fresh.inherited = nil
	}
}

func (m *newsModel) readmit() {
	m.t.Helper()
	m.observe()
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
	m.relaunch(child.Running[0])
	m.clear(m.root)
	m.root.record("").base = m.latest
	m.r.marks++
	applyFact(m.t, m.r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, m.r.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: m.latest, ApprovedVersion: m.latest, ApprovedMark: record.EventMark{Seq: m.r.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, m.r.engine, m.r.admission)
	m.opened()
	m.markOpenings(m.rows()...)
	m.startReviewer()
}

func (m *newsModel) relaunch(step record.RunningStep) {
	m.t.Helper()
	token := mustClaimToken(m.t, pathChild, step.Role)
	m.reserveLaunch(token)
	held, err := m.claims.Store.TaskClaimLaunches(m.r.ctx, token)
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
		if err := errors.Join(m.claims.Store.BindTaskProcess(m.r.ctx, launch, before.Generation),
			m.claims.Store.RecordTaskSession(m.r.ctx, launch, before.Session)); err != nil {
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
	err = m.taskRuntime(board).launchSelectedTask(m.r.ctx, snapshot, slot)
	if err != nil && !errors.Is(err, errModelWrite) {
		m.fail("relaunch %s's %s from the read of its tasks: %v", pathChild, step.Role, err)
	}
	m.settle(worker)
	after := worker.machine.Claim()
	confirmed := board.confirmed.Load()
	m.launchOwed = after.Pending == nil || after.Pending.TaskLaunch == nil || *after.Pending.TaskLaunch != launch.TaskLaunch
	switch held := before.Pending; {
	case err != nil:
	case before.State == supervise.StateWorking || held != nil && held.TaskLaunch == nil && !held.Relaunch():
		if confirmed != 0 {
			m.fail("the relaunch of %s's %s, which was %s holding %+v, confirmed %d task launches, want none: the task it holds goes to its agent first",
				pathChild, step.Role, before.State, held, confirmed)
		}
	case held == nil:
		if confirmed != 1 || after.Pending == nil || after.Pending.TaskLaunch == nil || *after.Pending.TaskLaunch != launch.TaskLaunch {
			m.fail("the relaunch of %s's %s, which was %s holding nothing, confirmed %d task launches (running process %t, session %q) and left it holding %+v, want launch %+v confirmed once and held for its agent",
				pathChild, step.Role, before.State, confirmed, before.Locator != nil, before.Session, after.Pending, launch.TaskLaunch)
		}
	}
	if wrote := m.agentRecords(); !slices.Equal(wrote, records) {
		m.fail("the relaunch of %s's %s from the read of its tasks left the records of the agents %v, where it found %v: only the entry of a step writes them",
			pathChild, step.Role, wrote, records)
	}
}

// reserveLaunch gives the claim the launch after its newest one where every launch of it has ended, as the task
// workflow's reservation does when it launches an attempt again (store reserveTaskLaunch). The news rigs give a worker
// an ended launch, so its news takes the legacy start; a relaunch through the task path binds the claim again, and
// from then its news waits for the task path (QueueTaskClaimApprovalNews).
func (m *newsModel) reserveLaunch(token claim.Token) {
	m.t.Helper()
	m.r.inTx(func(tx pgx.Tx) error {
		_, err := tx.Exec(m.r.ctx, `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token)
			select issue, task_key, team_run, attempt, launch + 1, claim_token from task_agent_launches
			where claim_token = $1
			  and not exists (select 1 from task_agent_launches open where open.claim_token = $1 and open.ended_at is null)
			order by launch desc limit 1`, string(token))
		return err
	})
}

// taskBound says whether the claim holds an active task binding, as settleNews reads it (taskClaimBindingTx).
func (m *newsModel) taskBound(token claim.Token) bool {
	m.t.Helper()
	var binding taskClaimBinding
	m.r.inTx(func(tx pgx.Tx) (err error) {
		binding, err = taskClaimBindingTx(m.r.ctx, tx, token)
		return err
	})
	return binding.active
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

func (b newsModelBoard) ConfirmTaskLaunch(_ context.Context, _, _ string, _ uint64, _ report.Binding) (report.Confirmation, error) {
	b.confirmed.Add(1)
	placement := b.placement
	return report.Confirmation{Placement: &placement}, nil
}

// taskRuntime is the daemon's task workflow over the model's records, claims and outbox, with board standing
// for Dispatch.
func (m *newsModel) taskRuntime(board newsModelBoard) *workflowRuntime {
	return &workflowRuntime{pool: m.r.pool, bootStore: m.claims.Store, dispatch: board, dispatchProject: "LEGION",
		projectID: "legion", outbox: m.r.runner, records: m.r.records, engine: m.r.engine, log: quietLogger(), now: time.Now}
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

func (m *newsModel) rootTask() {
	m.t.Helper()
	a := m.architect
	m.entry = max(m.entry, rolePhaseRow(m.t, m.r.pool, pathRoot, claim.RoleArchitect).Entry) + 1
	at := time.Date(2026, 11, 17, 9, 0, 0, 0, time.UTC).Add(time.Duration(m.entry) * time.Hour)
	stays := record.DecisionMark{Issue: pathRoot, Ref: fmt.Sprintf("dispatch://%s/ask/entry-%d-stays", pathRoot, m.entry),
		Decision: record.DecisionAskAnswered, Actor: "user:alice", At: at}
	replaced := stays
	replaced.Ref, replaced.At = fmt.Sprintf("dispatch://%s/ask/entry-%d-replaced", pathRoot, m.entry), at.Add(time.Minute)
	keep := func(marks ...record.DecisionMark) {
		m.r.inTx(func(tx pgx.Tx) error {
			for _, mark := range marks {
				if err := m.r.records.AddParkedDecision(m.r.ctx, tx, record.ParkedDecision{Issue: mark.Issue, Ref: mark.Ref,
					Decision: mark.Decision, Actor: mark.Actor, At: mark.At}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	keep(stays, replaced)
	task := fmt.Sprintf("A person decided on the tree of %s while nobody in it could hear them: %s and %s. Read each before you continue.",
		pathRoot, stays.Ref, replaced.Ref)
	m.r.architectRow(m.entry, task)
	if a.machine != nil {
		m.handle(a, supervise.StreamTurnStart{Claim: a.token})
	}
	request := record.SuperviseRequest{Op: "start", Tree: pathRoot, Role: claim.RoleArchitect, Generation: m.rootGen, Entry: m.entry, Task: task,
		Kept: &record.KeptDecisions{Decisions: []record.DecisionMark{stays, replaced}}}
	mark := m.r.lastRowID()
	m.r.inTx(func(tx pgx.Tx) error {
		row, err := record.NewOutboxRow(pathRoot, request, time.Now().UTC())
		if err != nil {
			return err
		}
		return m.r.records.Enqueue(m.r.ctx, tx, row)
	})
	if ran := m.r.run(func(row pathRow) bool {
		start, ok := row.payload.(record.SuperviseRequest)
		return ok && row.id > mark && row.issue == pathRoot && start.Op == "start" && start.Role == claim.RoleArchitect && start.Entry == m.entry
	}); len(ran) != 1 {
		m.fail("the root architect's starts of entry %d run = %d, want the one queued", m.entry, len(ran))
	}
	newer := replaced
	newer.At = replaced.At.Add(time.Hour)
	keep(newer)
	if a.machine == nil {
		a.machine, a.conn = m.r.connect(pathRoot, claim.RoleArchitect)
		m.settle(a)
	} else {
		m.handle(a, supervise.StreamTurnEnd{Claim: a.token})
	}
	m.observeAgent(a)
	if a.next == "" {
		m.fail("the root's architect was sent no task of entry %d: %+v", m.entry, a.machine.Claim().Pending)
	}
	if text := m.root.prompts[a.next].text; !strings.Contains(text, stays.Ref) || strings.Contains(text, replaced.Ref) {
		m.fail("the root's architect's task of entry %d is %q, want it naming %s alone: the narrowing, the step's own premise", m.entry, text, stays.Ref)
	}
	m.handle(a, supervise.StreamTurnStart{Claim: a.token})
	a.turn, a.next = a.next, ""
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
	claims, stored := m.storedClaims()
	for _, a := range m.agents() {
		if m.lagging(a, stored) {
			at := storedFrom(stored[a.token])
			a.behind = &at
		}
	}
	deps := m.r.sup.deps
	m.r.sup.stop()
	sup := newSupervisor(context.Background(), nil, "legion", "LEGION", m.t.TempDir(), quietLogger())
	deps.Conns = fake.NewConns()
	m.clock = &heldClock{}
	deps.Clock = m.clock
	sup.deps = deps
	m.t.Cleanup(sup.stop)
	if _, err := sup.restore(m.r.ctx, claims); err != nil {
		m.fail("restore the stored claims: %v", err)
	}
	m.r.sup, m.r.conns, m.r.runner.supervisor = sup, deps.Conns.(*fake.Conns), sup
	for _, a := range m.agents() {
		if a.machine == nil {
			continue
		}
		a.machine, a.conn = m.r.reconnect(a.row.issue, a.role, a.turn != "")
		a.seen, a.next = 0, ""
		if supervise.IsGone(a.machine.Claim().State) {
			continue
		}
		m.handle(a, supervise.StreamHello{Claim: a.token, Generation: a.machine.Claim().Generation})
	}
}

var architectNewsStarts = startOf(pathRoot, claim.RoleArchitect, true)

// architectFails ends a turn that ran no prompt of the daemon's with a refusal of the provider that cannot clear, which
// fails the root's architect while it holds nothing.
func (m *newsModel) architectFails() {
	m.t.Helper()
	a := m.architect
	m.handle(a, supervise.RequestTurnOutcome{Claim: a.token, Generation: a.machine.Claim().Generation, Sequence: uint64(1000 + m.step),
		Refused: true, Message: refusal400, HTTPStatus: 400, Unprompted: true})
	if held := a.machine.Claim(); held.State != supervise.StateFailed {
		m.fail("the root's architect is %s (%q) after a refusal that cannot clear, want it failed", held.State, held.Failure)
	}
}

// architectRetry is a person's retry of the failed root's architect: its new session answers and says that it is ready.
func (m *newsModel) architectRetry() {
	m.t.Helper()
	a := m.architect
	m.handle(a, supervise.RequestAskedRetry{Claim: a.token, By: supervise.AskedByOperator})
	a.machine, a.conn = m.r.connect(pathRoot, claim.RoleArchitect)
	a.seen, a.next = 0, ""
	m.settle(a)
	launch := a.machine.Claim().Generation
	applyFact(m.t, m.r.pool, "supervise", fmt.Sprintf("supervise:%s:%d:ready", a.token, launch),
		intake.ClaimReady{Issue: pathRoot, Role: claim.RoleArchitect, Launch: launch}, m.r.engine, m.r.admission)
	m.settle(a)
	if held := a.machine.Claim(); supervise.IsGone(held.State) {
		m.fail("the root's architect is %s after a person's retry, want it running", held.State)
	}
}

// newsModelRestRounds bounds the rounds in which looks at the news run with no step from outside.
const newsModelRestRounds = 4

// rest runs the looks at the news and the starts of news that wait, with no step from outside, until no look waits: the
// looks come to rest. A look that the end of a start queued again would go round here for ever.
func (m *newsModel) rest() {
	m.t.Helper()
	news := func(row pathRow) bool {
		request, ok := row.payload.(record.SuperviseRequest)
		return ok && request.Op == "start" && request.News
	}
	for range newsModelRestRounds {
		m.r.later(time.Hour)
		looks := len(m.r.run(ofKind(record.OutboxKindDesignChanges)))
		m.looks += looks
		m.wait()
		m.r.run(news)
		m.wait()
		m.observe()
		if looks == 0 && !slices.ContainsFunc(m.r.observe(), ofKind(record.OutboxKindDesignChanges)) {
			return
		}
	}
	m.fail("the looks at the news did not come to rest in %d rounds with no step from outside: outbox %s", newsModelRestRounds, m.outboxRows())
}
