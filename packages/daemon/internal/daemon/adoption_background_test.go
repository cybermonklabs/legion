package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var backgroundStart = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// launchReports is the record of activity reports the daemon reads (Deps.ClaimActivity), kept as
// the store keeps it: one report per launch, under the claim's token and the generation of the
// launch that sent it, since the store writes a report onto the launch it names and onto no other
// (store.PutClaimActivity). A read of a launch that has sent nothing, the claim's next launch
// among them, answers no report.
type launchReports struct {
	mu      sync.Mutex
	reports map[launchReportKey]supervise.ActivityReport
}

type launchReportKey struct {
	token      claim.Token
	generation uint64
}

func (l *launchReports) put(token claim.Token, generation uint64, r supervise.ActivityReport) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reports == nil {
		l.reports = map[launchReportKey]supervise.ActivityReport{}
	}
	l.reports[launchReportKey{token: token, generation: generation}] = r
}

func (l *launchReports) read(_ context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, held := l.reports[launchReportKey{token: token, generation: generation}]
	return r, held, nil
}

var errRelaunchRefused = errors.New("the tree's lifecycle refuses the launch")

// relaunchRefusingStore is outboxClaimStore whose lifecycle check refuses every launch once
// refuseRelaunches is called, as a tree lifecycle that will not have the claim launched does
// (supervise's checkLaunch). A claim whose process the runtime found gone then stays over that
// dead process, which still records its launch's generation (supervise's relaunchRefused).
type relaunchRefusingStore struct {
	*outboxClaimStore
	refuseMu sync.Mutex
	refusing bool
}

func (s *relaunchRefusingStore) refuseRelaunches() {
	s.refuseMu.Lock()
	defer s.refuseMu.Unlock()
	s.refusing = true
}

func (s *relaunchRefusingStore) CheckLaunch(context.Context, supervise.Claim) error {
	s.refuseMu.Lock()
	defer s.refuseMu.Unlock()
	if s.refusing {
		return errRelaunchRefused
	}
	return nil
}

type backgroundRig struct {
	*issueRig
	clock       *heldClock
	reports     *launchReports
	claims      *relaunchRefusingStore
	implementer claim.Token
	writing     *supervise.Machine
	tester      claim.Token
	waiting     *supervise.Machine
	testerConn  *fake.Conn
	// adoptionsBefore is how many working copies were adopted when the tester's task was
	// delivered (deliverTesterTask).
	adoptionsBefore int
	// ended is each claim whose work on the issue is over (endWork): the workflow's answer to
	// whether a claim still works its issue's current run (supervisor.worksCurrentRun), which the
	// supervisor asks of another claim whose background work would hold an adoption, is no for it,
	// and yes for every other claim. That yes stands for the architect, and for a worker the record
	// holds at an open step of the issue's current run that is not its retro: the implementer while
	// its implementing step is open, or the worker of another task of the plan at its own step. It
	// does not stand for a worker that has handed off: the workflow answers no for it once the issue
	// moves past its step (TestWorksCurrentRunAnswersFromTheClaimsOpenStep). So the tests below that
	// leave the implementer working while a tester's task waits for its job test how the hold works,
	// not a handoff, after which the daemon no longer holds the next task for that job.
	ended sync.Map
}

func newBackgroundRig(t *testing.T) *backgroundRig {
	t.Helper()
	r := &backgroundRig{issueRig: newIssueRig(t), clock: &heldClock{at: backgroundStart}, reports: &launchReports{},
		claims: &relaunchRefusingStore{outboxClaimStore: &outboxClaimStore{}}, testerConn: fake.NewConn()}
	// A machine takes its Deps when it is made, so they are set before any claim is.
	r.sup.deps.Store, r.sup.deps.Clock, r.sup.deps.ClaimActivity = r.claims, r.clock, r.reports.read
	r.sup.deps.IssueBackgroundWork = r.sup.claimBackgroundWork
	r.sup.worksCurrentRun = r.worksCurrentRun
	r.implementer, r.writing = r.ready(claim.RoleImplementer, fake.NewConn())
	r.tester, r.waiting = r.ready(claim.RoleTester, r.testerConn)
	return r
}

// worksCurrentRun answers the supervisor's question of whether c still works its issue's current
// run in the workflow's place (workflowRuntime.worksCurrentRun, which
// TestAMergersTaskWaitsForNoJobOfTheImplementerInItsRetro reads from a real record): yes, unless
// the test ended its work.
func (r *backgroundRig) worksCurrentRun(_ context.Context, c supervise.Claim) (bool, error) {
	_, over := r.ended.Load(c.Token)
	return !over, nil
}

// endWork has the workflow read token's claim as one whose work on the issue is over: its step
// ended, or the issue moved to a run where it works none.
func (r *backgroundRig) endWork(token claim.Token) { r.ended.Store(token, true) }

func (r *issueRig) sayReady(token claim.Token, m *supervise.Machine) {
	r.t.Helper()
	c := m.Claim()
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: token, Generation: c.Generation, Session: "ses-" + string(c.Role),
			SessionFile: "/sessions/" + string(c.Role) + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: token, Generation: c.Generation, Session: "ses-" + string(c.Role)},
	} {
		if err := m.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for %s at launch %d: %v", ev, token, c.Generation, err)
		}
	}
}

// takeTurn runs one turn of token's agent that no task started, as an Envoy message starts one,
// length long on the rig's clock. Its end is handed to the machine directly, so it wakes no other
// claim of the issue (wakeIssue): the test wakes the claim it holds when it chooses.
func (r *backgroundRig) takeTurn(token claim.Token, m *supervise.Machine, length time.Duration) {
	r.t.Helper()
	if err := m.Handle(r.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
		r.t.Fatalf("the start of %s's turn: %v", token, err)
	}
	r.clock.advance(length)
	if err := m.Handle(r.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
		r.t.Fatalf("the end of %s's turn: %v", token, err)
	}
	m.Wait()
}

func (r *backgroundRig) findGone(token claim.Token, m *supervise.Machine, displaced bool) {
	r.t.Helper()
	loc := m.Claim().Locator
	if loc == nil {
		r.t.Fatalf("%s records no process for the runtime to find gone", token)
	}
	err := m.Handle(r.ctx, supervise.RuntimeObservation{
		Observation: runtime.Observation{Locator: *loc, Kind: runtime.Gone, At: r.clock.Now(), Displaced: displaced},
	})
	if err != nil && !errors.Is(err, errRelaunchRefused) {
		r.t.Fatalf("the runtime's report that %s's process is gone: %v", token, err)
	}
	m.Wait()
}

func (r *backgroundRig) restart() {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	sup.deps.IssueInTurn, sup.deps.IssueBackgroundWork = sup.claimInTurn, sup.claimBackgroundWork
	sup.worksCurrentRun = r.sup.worksCurrentRun
	r.t.Cleanup(sup.stop)
	r.claims.mu.Lock()
	stored := make([]supervise.Claim, 0, len(r.claims.claims))
	for _, c := range r.claims.claims {
		stored = append(stored, supervise.StoredClaim(c))
	}
	r.claims.mu.Unlock()
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore: %v", err)
	}
	var implementer, tester bool
	r.sup = sup
	r.writing, implementer = sup.Machine(r.implementer)
	r.waiting, tester = sup.Machine(r.tester)
	if !implementer || !tester {
		r.t.Fatalf("the restart supervises the implementer %v and the tester %v, want both", implementer, tester)
	}
}

// deliverTesterTask hands the tester its phase task, which adopts the working copy the issue's
// roles share before its prompt (supervise's adopts), and waits for the send it may start.
func (r *backgroundRig) deliverTesterTask() {
	r.t.Helper()
	r.deliverTesterTaskIn("")
}

// deliverTesterTaskIn is deliverTesterTask for the phase task of the task whose working copy is
// branch: "" for the issue's own, and a task's own branch for that task's copy beside it.
func (r *backgroundRig) deliverTesterTaskIn(branch string) {
	r.t.Helper()
	r.adoptionsBefore = r.adoptions()
	if err := r.waiting.Handle(r.ctx, supervise.RequestDeliver{Claim: r.tester, Task: "test the branch", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1, Branch: branch}); err != nil {
		r.t.Fatalf("deliver the tester's task: %v", err)
	}
	r.waiting.Wait()
}

// workTaskA has the implementer's agent take the phase task of task a, in the issue's own working
// copy, and run its turn, length long on the rig's clock, to its prompt's result, which retires the
// task. Each event is handed to the machine directly, so the turn's end wakes no other claim of
// the issue (wakeIssue). The implementer's agent works on in task a's copy (ClaimView.AgentCopy).
func (r *backgroundRig) workTaskA(length time.Duration) {
	r.t.Helper()
	if err := r.writing.Handle(r.ctx, supervise.RequestDeliver{Claim: r.implementer, Task: "implement task a", ID: "outbox:1",
		Phase: phase.Implementing, Generation: 1}); err != nil {
		r.t.Fatalf("deliver the implementer's task: %v", err)
	}
	r.writing.Wait()
	registered, _ := r.conns.Conn(r.implementer)
	conn, ok := registered.(*fake.Conn)
	if !ok || len(conn.Prompts()) == 0 {
		r.t.Fatalf("the implementer was sent no prompt of task a over %T", registered)
	}
	prompts := conn.Prompts()
	sent := prompts[len(prompts)-1].DeliveryID
	if err := r.writing.Handle(r.ctx, supervise.StreamTurnStart{Claim: r.implementer}); err != nil {
		r.t.Fatalf("the start of task a's turn: %v", err)
	}
	r.clock.advance(length)
	for _, ev := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: r.implementer},
		supervise.StreamPromptResult{Claim: r.implementer, DeliveryID: sent, AgentInvoked: true},
	} {
		if err := r.writing.Handle(r.ctx, ev); err != nil {
			r.t.Fatalf("handle %T for task a's turn: %v", ev, err)
		}
	}
	r.writing.Wait()
	if p := r.writing.Claim().Pending; p != nil {
		r.t.Fatalf("the implementer holds %+v after task a's turn and result, want it retired", p)
	}
	if in := r.writing.View().AgentCopy; in != "legion/LEGION-209" {
		r.t.Fatalf("the implementer's agent works in %q after task a retired, want task a's copy, legion/LEGION-209", in)
	}
}

func (r *backgroundRig) wake() {
	r.t.Helper()
	if err := r.waiting.Handle(r.ctx, supervise.IssueTurnEnded{Claim: r.tester}); err != nil {
		r.t.Fatalf("wake %s: %v", r.tester, err)
	}
	r.waiting.Wait()
}

func (r *backgroundRig) requireHeld(why string) {
	r.t.Helper()
	if prompts := r.testerConn.Prompts(); len(prompts) != 0 {
		r.t.Fatalf("the tester was prompted %+v while %s; want its task held", prompts, why)
	}
	if got := r.adoptions(); got != r.adoptionsBefore {
		r.t.Fatalf("adoptions = %d while %s, want the %d made before it", got, why, r.adoptionsBefore)
	}
}

func (r *backgroundRig) requireTesterSent(when string) {
	r.t.Helper()
	if prompts := r.testerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "test the branch" {
		r.t.Fatalf("the tester was prompted %+v %s, want its own task once", prompts, when)
	}
	made := r.rt.CallsOf("AdoptWorkingCopy")
	if len(made) != r.adoptionsBefore+1 || made[r.adoptionsBefore].Identity.Name != "legion-tester[bot]" {
		r.t.Fatalf("adoptions = %+v %s, want one more, for the tester's App", made, when)
	}
}

// The daemon answers supervise's Deps.IssueBackgroundWork from every claim of the issue whose
// process may run, the asking claim's own included (claimBackgroundWork). A report of background
// work running holds the tester's phase task, adopting and sending nothing, until a later report of
// the same launch says nothing runs; the next trigger then adopts and sends the task. The report
// holds whatever turns its claim took after it was read: an Oh My Pi pane sends nothing new while
// its set of jobs is unchanged, so a turn an Envoy message starts after the job's report moves the
// claim's last turn past that report, and nothing replaces it. That later turn ends an hour before
// the task arrives, so the hold is not the grace a turn's end gets.
func TestAPhaseTaskWaitsForBackgroundWorkAClaimOfItsIssueReported(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		holder    claim.Role
		laterTurn bool
		over      bool
	}{
		{name: "the implementer's", holder: claim.RoleImplementer},
		{name: "the implementer's, before a later turn", holder: claim.RoleImplementer, laterTurn: true},
		{name: "the tester's own, before a later turn", holder: claim.RoleTester, laterTurn: true},
		{name: "the tester's own, though the workflow reads its work as over", holder: claim.RoleTester, over: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			holder, holding := rig.implementer, rig.writing
			if tc.holder == claim.RoleTester {
				holder, holding = rig.tester, rig.waiting
			}
			if tc.over {
				rig.endWork(holder)
			}
			launch := holding.Claim().Generation
			rig.clock.advance(time.Minute)
			reportedAt := rig.clock.Now()
			rig.reports.put(holder, launch, supervise.ActivityReport{At: reportedAt, Background: true, Kinds: []string{"async-job"}})
			if tc.laterTurn {
				rig.clock.advance(time.Minute)
				rig.takeTurn(holder, holding, time.Minute)
				if c := holding.Claim(); !c.LastTurnStart.After(reportedAt) {
					t.Fatalf("%s's last turn started at %s, want it after the report read at %s", holder, c.LastTurnStart, reportedAt)
				}
				rig.clock.advance(time.Hour)
			}

			rig.deliverTesterTask()
			rig.requireHeld("the reported job still ran")

			rig.clock.advance(time.Minute)
			rig.reports.put(holder, launch, supervise.ActivityReport{At: rig.clock.Now()})
			rig.wake()
			rig.requireTesterSent("once the job's session reported nothing running")
		})
	}
}

// A turn that has just ended may have started a job its session has not reported yet: an Oh My Pi
// pane reports a job at its next reading of its jobs, up to 5 s on. So a claim whose background
// work holds adoption (claimBackgroundWork: the adopting claim, or another that still works the
// issue's current run), and whose turn of the launch it runs ended less than turnEndReportGrace
// ago, holds a phase task's adoption until a report read at or after that turn's settle comes, or
// the grace runs out (awaitsTurnReport). The settle is the turn's end less turnEndReportBound, and
// no earlier than the turn's start. A report read inside the turn before it, as a reminder's
// reading sends one, says nothing of a job the turn started last, and one read before a turn
// shorter than that bound is no report of the turn. A report read within the bound of the end is
// the end's own, and holds nothing. A claim whose work on the issue is over owes no such report:
// its background work holds nothing, so the task goes at once.
//
// In each case ahead is how long before the turn's end the implementer's session read that nothing
// runs, and no report for zero; sent is whether the task goes at once; reported is whether the
// turn's own report then comes within the grace, else the grace runs out; and over is whether the
// workflow reads the implementer's work as over.
func TestAPhaseTaskWaitsOutTheReportOfATurnThatHasJustEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		turn     time.Duration
		ahead    time.Duration
		sent     bool
		reported bool
		over     bool
	}{
		{name: "no report, and the grace runs out", turn: time.Minute},
		{name: "a report from just before a turn shorter than the end's bound, and the grace runs out", turn: time.Second, ahead: 2 * time.Second},
		{name: "a report from inside the turn, and the grace runs out", turn: time.Minute, ahead: 30 * time.Second},
		{name: "a report within the end's bound", turn: time.Minute, ahead: 2 * time.Second, sent: true},
		{name: "no report, and the turn's own report comes", turn: time.Minute, reported: true},
		{name: "no report, of an implementer whose work is over", turn: time.Minute, over: true, sent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			launch := rig.writing.Claim().Generation
			rig.clock.advance(time.Minute)
			rig.takeTurn(rig.implementer, rig.writing, tc.turn)
			if tc.over {
				rig.endWork(rig.implementer)
			}
			if tc.ahead > 0 {
				end := rig.writing.Claim().LastTurnEnd
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: end.Add(-tc.ahead)})
			}
			rig.clock.advance(time.Second)

			rig.deliverTesterTask()
			if tc.sent {
				rig.requireTesterSent("beside the report of the implementer's turn's end")
				return
			}
			rig.requireHeld("the implementer's turn had just ended with no report of it")

			if tc.reported {
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
			} else {
				// 16 s after the turn's end: past the grace, 13 s from that end (turnEndReportGrace).
				rig.clock.advance(15 * time.Second)
			}
			rig.wake()
			rig.requireTesterSent("once the implementer's turn was reported or its grace ran out")
		})
	}
}

// Background work goes on in the working copy of the task whose turn started it after that task
// retired, so the daemon's answer to which claim of an issue holds an adoption on background work
// (claimBackgroundWork) names only a claim whose agent may work in the working copy a phase task
// adopts (supervise.ClaimView.MayWorkIn), and the adopting claim itself. The implementer's turn of
// task a, in the issue's own working copy, has ended and its task retired: a report of its job
// running, and the grace its turn's own report is owed, each hold the tester's task of that copy
// and not its task of task b's copy, beside it. An implementer whose copy its machine does not
// know, as one that has taken no phase task, holds a task of every copy.
func TestBackgroundWorkHoldsOnlyAPhaseTaskOfAWorkingCopyItMayRunIn(t *testing.T) {
	t.Parallel()
	const taskB = "legion/LEGION-209.b"
	for _, tc := range []struct {
		name   string
		tookA  bool
		job    bool
		branch string
		sent   bool
	}{
		{name: "a job of task a's, beside task b's copy", tookA: true, job: true, branch: taskB, sent: true},
		{name: "a job of task a's, under task a's copy", tookA: true, job: true},
		{name: "the report task a's turn is owed, beside task b's copy", tookA: true, branch: taskB, sent: true},
		{name: "the report task a's turn is owed, under task a's copy", tookA: true},
		{name: "a job of an agent in no copy its machine knows, beside task b's copy", job: true, branch: taskB},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			launch := rig.writing.Claim().Generation
			rig.clock.advance(time.Minute)
			if tc.tookA {
				rig.workTaskA(time.Minute)
			}
			if tc.job {
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			}
			rig.clock.advance(time.Second)

			rig.deliverTesterTaskIn(tc.branch)
			if tc.sent {
				rig.requireTesterSent("beside the implementer's work in another working copy")
				if made := rig.rt.CallsOf("AdoptWorkingCopy"); made[rig.adoptionsBefore].Branch != tc.branch {
					t.Fatalf("the tester adopted %q, want %q", made[rig.adoptionsBefore].Branch, tc.branch)
				}
				return
			}
			rig.requireHeld("the implementer's work may run in the tester's working copy")

			if tc.job {
				rig.clock.advance(time.Minute)
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
			} else {
				// Past the grace, 13 s from the turn's end (turnEndReportGrace).
				rig.clock.advance(15 * time.Second)
			}
			rig.wake()
			rig.requireTesterSent("once the implementer's work was reported over or its grace ran out")
		})
	}
}

// The adopting claim's own job holds its next phase task whatever working copy that task adopts:
// the job runs in the copy the claim's agent works in, which the task's prompt would move, and that
// copy would then read as free to the next claim that adopts it (claimBackgroundWork). The tester
// takes a task of the issue's own working copy, its turn ends and the task retires, and its job of
// that task runs on: its next task, of task b's copy, waits until the job is reported over.
func TestAClaimsOwnJobHoldsItsNextPhaseTaskOfAnotherWorkingCopy(t *testing.T) {
	t.Parallel()
	rig := newBackgroundRig(t)
	launch := rig.waiting.Claim().Generation
	rig.clock.advance(time.Minute)
	rig.deliverTesterTask()
	rig.requireTesterSent("with nothing running")
	sent := rig.testerConn.Prompts()[0].DeliveryID
	if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.tester}); err != nil {
		t.Fatalf("the start of the tester's turn: %v", err)
	}
	rig.clock.advance(time.Minute)
	for _, ev := range []supervise.Event{
		supervise.StreamTurnEnd{Claim: rig.tester},
		supervise.StreamPromptResult{Claim: rig.tester, DeliveryID: sent, AgentInvoked: true},
	} {
		if err := rig.waiting.Handle(rig.ctx, ev); err != nil {
			t.Fatalf("handle %T for the tester's turn: %v", ev, err)
		}
	}
	rig.waiting.Wait()
	if p := rig.waiting.Claim().Pending; p != nil {
		t.Fatalf("the tester holds %+v after its turn and result, want it retired", p)
	}
	if in := rig.waiting.View().AgentCopy; in != "legion/LEGION-209" {
		t.Fatalf("the tester's agent works in %q after its task retired, want the issue's own copy", in)
	}
	rig.reports.put(rig.tester, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
	rig.clock.advance(time.Second)

	before := rig.adoptions()
	if err := rig.waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: rig.tester, Task: "test task b", ID: "outbox:3",
		Phase: phase.Testing, Generation: 1, Branch: "legion/LEGION-209.b"}); err != nil {
		t.Fatalf("deliver the tester's task of task b: %v", err)
	}
	rig.waiting.Wait()
	if prompts := rig.testerConn.Prompts(); len(prompts) != 1 {
		t.Fatalf("the tester was prompted %+v while its own job ran, want its task of task b held", prompts)
	}
	if got := rig.adoptions(); got != before {
		t.Fatalf("adoptions = %d while the tester's own job ran, want the %d made before", got, before)
	}

	rig.clock.advance(time.Minute)
	rig.reports.put(rig.tester, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.wake()
	if prompts := rig.testerConn.Prompts(); len(prompts) != 2 || prompts[1].Message != "test task b" {
		t.Fatalf("the tester was prompted %+v once its job was reported over, want its task of task b", prompts)
	}
	if made := rig.rt.CallsOf("AdoptWorkingCopy"); len(made) != before+1 || made[before].Branch != "legion/LEGION-209.b" {
		t.Fatalf("adoptions = %+v, want one more, of task b's copy", made)
	}
}

// Having sent no report holds no phase task's adoption for a worker that has taken no turn of the
// launch it runs (awaitsTurnReport): nothing of that launch can have started a job a report would
// name. So the tester's task goes at once beside an implementer fresh from its launch, and beside
// one whose last turn ended seconds ago in a process the runtime then found gone, which the daemon
// relaunched.
func TestAPhaseTaskDoesNotWaitOnAWorkerThatHasTakenNoTurnOfItsLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		relaunched bool
	}{
		{name: "fresh from its launch"},
		{name: "relaunched since its last turn", relaunched: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			if tc.relaunched {
				launch := rig.writing.Claim().Generation
				rig.clock.advance(time.Minute)
				rig.takeTurn(rig.implementer, rig.writing, time.Minute)
				rig.clock.advance(time.Second)
				rig.findGone(rig.implementer, rig.writing, false)
				if c := rig.writing.Claim(); c.Generation == launch {
					t.Fatalf("the implementer runs launch %d once its process was found gone, want its relaunch", c.Generation)
				}
				rig.clock.advance(time.Second)
				rig.sayReady(rig.implementer, rig.writing)
				// Let the non-phase relaunch prompt settle before testing the report hold.
				// A different claim's send in flight is an independent reason to hold adoption.
				rig.writing.Wait()
				rig.clock.advance(time.Second)
				if c := rig.writing.Claim(); c.State != supervise.StateReady || !c.LastReady.After(c.LastTurnStart) {
					t.Fatalf("the relaunched implementer is %s, ready at %s after a turn that started at %s; want it ready after that turn",
						c.State, c.LastReady, c.LastTurnStart)
				}
			}

			rig.deliverTesterTask()
			rig.requireTesterSent("beside an implementer that has taken no turn of its launch")
		})
	}
}

func TestAPhaseTaskDoesNotWaitOnBackgroundWorkOfAProcessFoundGone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		refused   bool
		restarted bool
		displaced bool
	}{
		{name: "its relaunch refused", refused: true},
		{name: "its relaunch refused, and the daemon restarted", refused: true, restarted: true},
		{name: "displaced and its relaunch refused", refused: true, displaced: true},
		{name: "relaunched"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			launch := rig.writing.Claim().Generation
			rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
			if tc.refused {
				rig.claims.refuseRelaunches()
			}
			rig.clock.advance(time.Minute)
			rig.findGone(rig.implementer, rig.writing, tc.displaced)
			if tc.restarted {
				rig.restart()
			}
			view := rig.writing.View()
			wantGone := !tc.restarted
			wantCharged := !tc.displaced
			if tc.refused && (view.Generation != launch || view.RunsNothing() || view.DeathCharged != wantCharged || view.ProcessGone != wantGone) {
				t.Fatalf("the implementer is %s at launch %d, process gone %v, death charged %v; want launch %d over a dead process, charged %v, gone %v",
					view.State, view.Generation, view.ProcessGone, view.DeathCharged, launch, wantCharged, wantGone)
			}
			if !tc.refused && view.Generation == launch {
				t.Fatalf("the implementer runs launch %d once its process was found gone, want its relaunch", view.Generation)
			}

			rig.deliverTesterTask()
			rig.requireTesterSent("once the implementer's process was found gone")
		})
	}
}

func TestAPhaseTaskStillWaitsForAnArchitectsBackgroundWork(t *testing.T) {
	t.Parallel()
	rig := newBackgroundRig(t)
	architect, overseeing := rig.ready(claim.RoleArchitect, fake.NewConn())
	launch := overseeing.Claim().Generation
	rig.reports.put(architect, launch, supervise.ActivityReport{
		At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"},
	})
	if err := overseeing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: architect}); err != nil {
		t.Fatalf("start the architect's turn: %v", err)
	}
	rig.clock.advance(time.Minute)

	rig.deliverTesterTask()
	rig.requireHeld("the architect reported background work running")

	rig.reports.put(architect, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.wake()
	rig.requireTesterSent("once the architect's background work ended while its turn stayed open")
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s after the tester adopted, want its turn still open", view.State)
	}
}

// A claim kept across a new run of its issue serves the run it last took a task of until a turn
// confirms a task of the new run (supervise.Claim.ServingRun), and the new run's phase task adopts
// the working copy the issue's roles share, so it waits while another claim of the issue works
// there (claimInTurn, claimBackgroundWork). The tester here served run 1, and the issue moved to
// run 2 with the tester's task of it pending. The implementer took task a in the issue's own copy,
// and its session keeps a job running there: a watcher that starts its agent's next turn each time
// it reports, and that the agent then starts again.
//
// While the implementer is in a turn, the task waits in both cases: a turn holds whatever the
// claim works. Once that turn ends, where the implementer's work on the issue is over (its step
// ended: endWork), its job holds nothing, and the task goes: the tester takes it, and once its turn
// confirms it, the tester serves run 2. Where the implementer still works its step (the control),
// its job holds the task as before, until its session reports nothing running. The fault: the job
// of a claim whose work was over held every later phase task of the issue with no end, so the
// tester never took the new run's task and went on serving run 1.
func TestAJobOfAClaimWhoseWorkIsOverHoldsNoLaterPhaseTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		over bool
	}{
		{name: "the implementer's work on the issue is over", over: true},
		{name: "the implementer still works its step", over: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			deliver := func(id, task string, run uint64) {
				t.Helper()
				if err := rig.waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: rig.tester, Task: task, ID: id,
					Phase: phase.Testing, Generation: run}); err != nil {
					t.Fatalf("deliver the tester's task of run %d: %v", run, err)
				}
				rig.waiting.Wait()
			}
			// takeTask runs the tester's turn of the prompt it was sent last to its result, which
			// confirms the task and retires it.
			takeTask := func(task string) {
				t.Helper()
				prompts := rig.testerConn.Prompts()
				if len(prompts) == 0 || prompts[len(prompts)-1].Message != task {
					t.Fatalf("the tester was prompted %+v, want its last prompt %q", prompts, task)
				}
				sent := prompts[len(prompts)-1].DeliveryID
				if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.tester}); err != nil {
					t.Fatalf("the start of the tester's turn of %q: %v", task, err)
				}
				rig.clock.advance(time.Minute)
				for _, ev := range []supervise.Event{
					supervise.StreamTurnEnd{Claim: rig.tester},
					supervise.StreamPromptResult{Claim: rig.tester, DeliveryID: sent, AgentInvoked: true},
				} {
					if err := rig.waiting.Handle(rig.ctx, ev); err != nil {
						t.Fatalf("handle %T for the tester's turn of %q: %v", ev, task, err)
					}
				}
				rig.waiting.Wait()
				if p := rig.waiting.Claim().Pending; p != nil {
					t.Fatalf("the tester holds %+v after its turn of %q and its result, want it retired", p, task)
				}
			}

			rig.clock.advance(time.Minute)
			deliver("outbox:10", "test run 1", 1)
			takeTask("test run 1")
			if served := rig.waiting.Claim().ServingGeneration; served != 1 {
				t.Fatalf("the tester serves run %d after its task of run 1, want 1", served)
			}

			rig.clock.advance(time.Minute)
			rig.workTaskA(time.Minute)
			if tc.over {
				rig.endWork(rig.implementer)
			}
			launch := rig.writing.Claim().Generation
			jobRuns := func() {
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			}
			jobRuns()
			rig.clock.advance(time.Minute)

			// The job's report starts a turn of the implementer's own, and the issue's run 2 hands
			// the tester its task meanwhile.
			if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.implementer}); err != nil {
				t.Fatalf("the start of the implementer's own turn: %v", err)
			}
			rig.writing.Wait()
			adopted := rig.adoptions()
			deliver("outbox:11", "test run 2", 2)
			requireRunTwoHeld := func(why string) {
				t.Helper()
				if prompts := rig.testerConn.Prompts(); len(prompts) != 1 {
					t.Fatalf("the tester was prompted %+v while %s; want its task of run 2 held", prompts, why)
				}
				if got := rig.adoptions(); got != adopted {
					t.Fatalf("adoptions = %d while %s, want the %d made before", got, why, adopted)
				}
				if served := rig.waiting.Claim().ServingGeneration; served != 1 {
					t.Fatalf("the tester serves run %d while %s, want run 1", served, why)
				}
			}
			requireRunTwoHeld("the implementer is in a turn in the copy they share")

			// The turn ends, and the session's report at its end says the job runs on.
			rig.clock.advance(time.Minute)
			if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: rig.implementer}); err != nil {
				t.Fatalf("the end of the implementer's own turn: %v", err)
			}
			rig.writing.Wait()
			jobRuns()
			rig.wake()
			if !tc.over {
				requireRunTwoHeld("the implementer, which still works its step, reported its job running")
				rig.clock.advance(time.Minute)
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
				rig.wake()
			}

			prompts := rig.testerConn.Prompts()
			if len(prompts) != 2 || prompts[1].Message != "test run 2" {
				t.Fatalf("the tester was prompted %+v, want its task of run 2 after its task of run 1", prompts)
			}
			if made := rig.rt.CallsOf("AdoptWorkingCopy"); len(made) != adopted+1 || made[adopted].Identity.Name != "legion-tester[bot]" {
				t.Fatalf("adoptions = %+v, want one more, for the tester's App", made)
			}
			takeTask("test run 2")
			if served := rig.waiting.Claim().ServingGeneration; served != 2 {
				t.Fatalf("the tester serves run %d after its turn took its task of run 2, want 2", served)
			}
		})
	}
}

// A claim's own job never holds its own phase task (supervise.Machine.AdoptionClaim): its jobs are
// its own agent's, and that agent is the one the task goes to. The tester's agent is in a turn of
// its own when its task of run 2 is to go, and its session reports a job of its own running. The
// turn's end is where the task is sent: one the daemon saw start, or one the agent named when it
// answered the task's first send busy, as an implementer's agent answered on a project's daemon
// before its own job held its task for 60 hours.
//
// In each case the task goes at that turn's end, whatever copy it adopts, and the tester then
// serves run 2. Where the task moves the tester to another copy, the copy it leaves stays one its
// jobs may run in (supervise.ClaimView.JobsMayRunIn), so the control holds: the implementer's task
// of the copy the tester left waits while the tester's job runs, and goes once its session reports
// nothing running. The fault: the tester's own job held its task of run 2 for as long as its
// session reported a job running, a watcher that starts its next turn each time it reports, with
// no end.
func TestAClaimsOwnJobHoldsNoTaskOfItsOwnAndTheCopyItLeavesStillHoldsOthers(t *testing.T) {
	t.Parallel()
	const taskB = "legion/LEGION-209.b"
	for _, tc := range []struct {
		name   string
		knows  bool
		branch string
		busy   bool
	}{
		{name: "its machine does not know the copy it works in"},
		{name: "a task of the copy it works in", knows: true},
		{name: "a task of another copy", knows: true, branch: taskB},
		{name: "a task of another copy, after the agent answered its first send busy", knows: true, branch: taskB, busy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			// takeTask runs the tester's turn of the prompt it was sent last to its result, which
			// confirms the task and retires it.
			takeTask := func(task string) {
				t.Helper()
				prompts := rig.testerConn.Prompts()
				if len(prompts) == 0 || prompts[len(prompts)-1].Message != task {
					t.Fatalf("the tester was prompted %+v, want its last prompt %q", prompts, task)
				}
				sent := prompts[len(prompts)-1].DeliveryID
				if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.tester}); err != nil {
					t.Fatalf("the start of the tester's turn of %q: %v", task, err)
				}
				rig.clock.advance(time.Minute)
				for _, ev := range []supervise.Event{
					supervise.StreamTurnEnd{Claim: rig.tester},
					supervise.StreamPromptResult{Claim: rig.tester, DeliveryID: sent, AgentInvoked: true},
				} {
					if err := rig.waiting.Handle(rig.ctx, ev); err != nil {
						t.Fatalf("handle %T for the tester's turn of %q: %v", ev, task, err)
					}
				}
				rig.waiting.Wait()
				if p := rig.waiting.Claim().Pending; p != nil {
					t.Fatalf("the tester holds %+v after its turn of %q and its result, want it retired", p, task)
				}
			}
			deliver := func() {
				t.Helper()
				if err := rig.waiting.Handle(rig.ctx, supervise.RequestDeliver{Claim: rig.tester, Task: "test run 2", ID: "outbox:12",
					Phase: phase.Testing, Generation: 2, Branch: tc.branch}); err != nil {
					t.Fatalf("deliver the tester's task of run 2: %v", err)
				}
				rig.waiting.Wait()
			}

			rig.clock.advance(time.Minute)
			if tc.knows {
				rig.deliverTesterTask()
				rig.requireTesterSent("with nothing running")
				takeTask("test the branch")
				if in := rig.waiting.View().AgentCopy; in != "legion/LEGION-209" {
					t.Fatalf("the tester's agent works in %q after its task of run 1, want the issue's own copy", in)
				}
			} else if in := rig.waiting.View().AgentCopy; in != "" {
				t.Fatalf("the tester's machine knows its agent works in %q before any task, want no copy", in)
			}
			launch := rig.waiting.Claim().Generation
			jobRuns := func() {
				rig.reports.put(rig.tester, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			}
			rig.clock.advance(time.Minute)
			if tc.busy {
				// The task's first send goes with nothing running, and the agent answers it busy: a
				// turn of its own had begun, in which its session then reports a job of its own.
				deliver()
				prompts := rig.testerConn.Prompts()
				if len(prompts) == 0 || prompts[len(prompts)-1].Message != "test run 2" {
					t.Fatalf("the tester was prompted %+v, want the first send of its task of run 2", prompts)
				}
				if err := rig.waiting.Handle(rig.ctx, supervise.StreamLateRefusal{Claim: rig.tester, DeliveryID: prompts[len(prompts)-1].DeliveryID,
					Error: "Agent is already processing.", Outcome: runtime.OutcomeAgentBusy}); err != nil {
					t.Fatalf("the agent's busy answer to the first send: %v", err)
				}
				rig.waiting.Wait()
				if c := rig.waiting.Claim(); c.State != supervise.StateWorking {
					t.Fatalf("the tester is %s after its agent answered busy, want it recorded working for that turn", c.State)
				}
				rig.clock.advance(time.Minute)
				jobRuns()
			} else {
				jobRuns()
				rig.clock.advance(time.Minute)
				if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.tester}); err != nil {
					t.Fatalf("the start of the tester's own turn: %v", err)
				}
				rig.waiting.Wait()
				deliver()
			}
			before := len(rig.testerConn.Prompts())
			adopted := rig.adoptions()

			rig.clock.advance(time.Minute)
			if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: rig.tester}); err != nil {
				t.Fatalf("the end of the tester's turn: %v", err)
			}
			rig.waiting.Wait()
			if prompts := rig.testerConn.Prompts(); len(prompts) != before+1 || prompts[before].Message != "test run 2" {
				t.Fatalf("the tester was prompted %+v at its turn's end while its own job ran, want its task of run 2 after the %d before it", prompts, before)
			}
			if made := rig.rt.CallsOf("AdoptWorkingCopy"); len(made) != adopted+1 || made[adopted].Branch != tc.branch {
				t.Fatalf("adoptions = %+v, want one more, of %q", made, tc.branch)
			}
			takeTask("test run 2")
			if served := rig.waiting.Claim().ServingGeneration; served != 2 {
				t.Fatalf("the tester serves run %d after its turn took its task of run 2, want 2", served)
			}
			if tc.branch == "" {
				return
			}

			// The control: the tester's job still runs in the copy it left, and holds the
			// implementer's task of that copy until its session reports nothing running.
			registered, _ := rig.conns.Conn(rig.implementer)
			implementerConn, ok := registered.(*fake.Conn)
			if !ok {
				t.Fatalf("the implementer's connection is %T, want the rig's fake", registered)
			}
			rig.clock.advance(time.Minute)
			jobRuns()
			rig.clock.advance(time.Minute)
			left := rig.adoptions()
			if err := rig.writing.Handle(rig.ctx, supervise.RequestDeliver{Claim: rig.implementer, Task: "implement more", ID: "outbox:40",
				Phase: phase.Implementing, Generation: 2}); err != nil {
				t.Fatalf("deliver the implementer's task of the issue's copy: %v", err)
			}
			rig.writing.Wait()
			if prompts := implementerConn.Prompts(); len(prompts) != 0 || rig.adoptions() != left {
				t.Fatalf("the implementer was prompted %+v (adoptions %d, %d before) while the tester's job ran in the copy it left, want its task held",
					prompts, rig.adoptions(), left)
			}
			rig.clock.advance(time.Minute)
			rig.reports.put(rig.tester, launch, supervise.ActivityReport{At: rig.clock.Now()})
			if err := rig.writing.Handle(rig.ctx, supervise.IssueTurnEnded{Claim: rig.implementer}); err != nil {
				t.Fatalf("wake the implementer: %v", err)
			}
			rig.writing.Wait()
			if prompts := implementerConn.Prompts(); len(prompts) != 1 || prompts[0].Message != "implement more" {
				t.Fatalf("the implementer was prompted %+v once the tester's job was reported over, want its task once", prompts)
			}
		})
	}
}
