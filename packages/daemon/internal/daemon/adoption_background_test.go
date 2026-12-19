package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
}

func newBackgroundRig(t *testing.T) *backgroundRig {
	t.Helper()
	return newBackgroundRigWith(t, nil)
}

// newBackgroundRigWith is newBackgroundRig with configure run on the supervisor's Deps before the
// first claim is made, since a machine takes its Deps when it is made; nil configures nothing.
func newBackgroundRigWith(t *testing.T, configure func(*supervise.Deps)) *backgroundRig {
	t.Helper()
	r := &backgroundRig{issueRig: newIssueRig(t), clock: &heldClock{at: backgroundStart}, reports: &launchReports{},
		claims: &relaunchRefusingStore{outboxClaimStore: &outboxClaimStore{}}, testerConn: fake.NewConn()}
	r.sup.deps.Store, r.sup.deps.Clock, r.sup.deps.ClaimActivity = r.claims, r.clock, r.reports.read
	r.sup.deps.IssueBackgroundWork = r.sup.claimBackgroundWork
	if configure != nil {
		configure(&r.sup.deps)
	}
	r.implementer, r.writing = r.ready(claim.RoleImplementer, fake.NewConn())
	r.tester, r.waiting = r.ready(claim.RoleTester, r.testerConn)
	return r
}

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

// restart stops the daemon's supervisor and restores every claim from the store into a new one,
// with each claim's stored delivery as its pending task, as the store reads a claim's row with its
// pending_task_deliveries row (store's scanClaim), which supervise.StoredClaim leaves out.
func (r *backgroundRig) restart() {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	sup.deps.IssueInTurn, sup.deps.IssueBackgroundWork = sup.claimInTurn, sup.claimBackgroundWork
	r.t.Cleanup(sup.stop)
	r.claims.mu.Lock()
	stored := make([]supervise.Claim, 0, len(r.claims.claims))
	for token, c := range r.claims.claims {
		c = supervise.StoredClaim(c)
		if d, held := r.claims.deliveries[token]; held {
			c.Pending = &d
		}
		stored = append(stored, c)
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
	}{
		{name: "the implementer's", holder: claim.RoleImplementer},
		{name: "the implementer's, before a later turn", holder: claim.RoleImplementer, laterTurn: true},
		{name: "the tester's own, before a later turn", holder: claim.RoleTester, laterTurn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			holder, holding := rig.implementer, rig.writing
			if tc.holder == claim.RoleTester {
				holder, holding = rig.tester, rig.waiting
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
// pane reports a job at its next reading of its jobs, up to 5 s on. So a claim whose turn of the
// launch it runs ended less than turnEndReportGrace ago holds a phase task's adoption until a
// report read at or after that turn's settle comes, or the grace runs out (awaitsTurnReport). The
// settle is the turn's end less turnEndReportBound, and no earlier than the turn's start. A report
// read inside the turn before it, as a reminder's reading sends one, says nothing of a job the turn
// started last, and one read before a turn shorter than that bound is no report of the turn. A
// report read within the bound of the end is the end's own, and holds nothing.
//
// In each case ahead is how long before the turn's end the implementer's session read that nothing
// runs, and no report for zero; sent is whether the task goes at once; and reported is whether the
// turn's own report then comes within the grace, else the grace runs out.
func TestAPhaseTaskWaitsOutTheReportOfATurnThatHasJustEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		turn     time.Duration
		ahead    time.Duration
		sent     bool
		reported bool
	}{
		{name: "no report, and the grace runs out", turn: time.Minute},
		{name: "a report from just before a turn shorter than the end's bound, and the grace runs out", turn: time.Second, ahead: 2 * time.Second},
		{name: "a report from inside the turn, and the grace runs out", turn: time.Minute, ahead: 30 * time.Second},
		{name: "a report within the end's bound", turn: time.Minute, ahead: 2 * time.Second, sent: true},
		{name: "no report, and the turn's own report comes", turn: time.Minute, reported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			launch := rig.writing.Claim().Generation
			rig.clock.advance(time.Minute)
			rig.takeTurn(rig.implementer, rig.writing, tc.turn)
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

// A review role — the reviewer, or a review role the deployment defines — works in the issue's one
// workspace, as every role does, so its turn and its background job each hold a writer's adoption
// of that working copy alone, whatever launch it records (supervise.Claim.ReviewLaunchGeneration).
// While the review role is in a turn and no claim of the issue has sent an activity report, the
// tester's phase task waits, across a wake a minute later. Each launch= case is a review claim
// restored working at that launch: it reports a job running and ends its turn, and a minute on,
// past the grace a turn's end gets (turnEndReportGrace), the job alone still holds the task, until
// a later report says nothing runs and the next wake sends it. Each started-turn case is a review
// claim walked to ready that starts a turn: the turn's end goes through the daemon's feed, and the
// daemon's own wake of the issue's other claims at that end (wakeIssue) sends the task, with no
// wake from the test.
func TestReviewProcessesProtectTheSharedCheckout(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	type reviewShape struct {
		name    string
		started bool
		launch  uint64
	}
	shapes := []reviewShape{{name: "launch=0"}, {name: "launch=1", launch: 1}, {name: "launch=2", launch: 2},
		{name: "started-turn", started: true}}
	for _, role := range []claim.Role{claim.RoleReviewer, "security-reviewer", "critic"} {
		for _, shape := range shapes {
			t.Run(fmt.Sprintf("%s/%s", role, shape.name), func(t *testing.T) {
				t.Parallel()
				rig := newBackgroundRig(t)
				deployment := stepplan.Deployment{Roles: stepplan.BuiltinRoles()}
				deployment.Roles[string(role)] = stepplan.RoleDef{Name: string(role), Type: stepplan.TypeReview}
				rig.sup.deps.RoleCommits = deployment.CommitsOf(nil)
				var token claim.Token
				var holder *supervise.Machine
				if shape.started {
					token, holder = rig.ready(role, fake.NewConn())
					if err := holder.Handle(rig.ctx, supervise.StreamTurnStart{Claim: token}); err != nil {
						t.Fatalf("the start of the %s's turn: %v", role, err)
					}
					holder.Wait()
				} else {
					var err error
					token, err = claim.NewToken(rig.project, issue, role)
					if err != nil {
						t.Fatal(err)
					}
					c := liveClaim(2, token, rig.sup.deps.PluginContract)
					c.Token, c.Project, c.Tree, c.Issue, c.Role = token, rig.project, "LEGION-208", issue, role
					c.Generation, c.ReviewLaunchGeneration = 2, shape.launch
					c.ReviewLaunchHead = "the-review-head"
					if holder, _, err = rig.sup.Create(rig.ctx, c, ""); err != nil {
						t.Fatal(err)
					}
					rig.conns.Register(token, fake.NewConn())
				}
				generation := holder.Claim().Generation
				adoption := supervise.AdoptionCopy{Issue: issue, Branch: claim.IssueBranch(issue), Claim: rig.tester}

				// No claim has sent an activity report, so only the review role's turn can hold
				// the tester's task.
				if v := holder.View(); v.State != supervise.StateWorking || v.Role != role {
					t.Fatalf("the review claim is %s as %s, want the %s working", v.State, v.Role, role)
				}
				if got, err := rig.sup.claimBackgroundWork(rig.ctx, adoption); err != nil || got.Holder != "" {
					t.Fatalf("background holder = %+v, %v with no activity report, want none", got, err)
				}
				// An error, not a stop, so a rule that misses the review turn still reaches the
				// hold below.
				if got, _, holds := rig.sup.claimInTurn(adoption); !holds || got != token {
					t.Errorf("turn holder = %s, %t, want the %s %s", got, holds, role, token)
				}
				rig.deliverTesterTask()
				rig.requireHeld(fmt.Sprintf("the %s was in a turn, with no activity report", role))
				rig.clock.advance(time.Minute)
				rig.wake()
				rig.requireHeld(fmt.Sprintf("the %s was still in its turn a minute later, after a wake", role))

				if shape.started {
					// A report read at the turn's end says nothing runs, so the end's grace holds
					// nothing. The end is posted to the review claim's feed, as the daemon's stream
					// posts it, and that feed wakes the issue's other claims once the review claim
					// has recorded it (wakeIssue); the test wakes no claim itself.
					rig.reports.put(token, generation, supervise.ActivityReport{At: rig.clock.Now()})
					if !rig.sup.post(token, supervise.StreamTurnEnd{Claim: token}) {
						t.Fatalf("the daemon took no end of the %s's turn", role)
					}
					testwait.WithinPolling(t, 10*time.Second, 50*time.Millisecond,
						fmt.Sprintf("the tester's task, sent by the daemon's own wake at the %s's turn end", role),
						func() bool { return len(rig.testerConn.Prompts()) == 1 })
					rig.requireTesterSent(fmt.Sprintf("once the daemon woke the issue at the %s's turn end", role))
					return
				}

				// The job alone: the review role reports a job running and ends its turn, and a
				// minute on, past turnEndReportGrace, the hold is the job's, not the grace's. An
				// error, not a stop, so a rule that drops the job's hold still reaches the hold.
				rig.reports.put(token, generation, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
				if err := holder.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
					t.Fatalf("the end of the %s's turn: %v", role, err)
				}
				holder.Wait()
				rig.clock.advance(time.Minute)
				if got, err := rig.sup.claimBackgroundWork(rig.ctx, adoption); err != nil || got.Holder != token || got.AwaitingReport {
					t.Errorf("background holder = %+v, %v a minute after the %s's turn ended, want its job's hold, awaiting no report", got, err, role)
				}
				rig.wake()
				rig.requireHeld(fmt.Sprintf("the %s's turn ended a minute ago but its background job still ran", role))
				rig.clock.advance(time.Minute)
				rig.reports.put(token, generation, supervise.ActivityReport{At: rig.clock.Now()})
				rig.wake()
				rig.requireTesterSent(fmt.Sprintf("after the %s ended its turn and reported no background work", role))
			})
		}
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

// adoptionRefusals records each refusal the machines tell (supervise's Deps.AdoptionRefused), in
// the order they tell them.
type adoptionRefusals struct {
	mu   sync.Mutex
	told []adoptionRefusalTold
}

type adoptionRefusalTold struct {
	waiting supervise.Claim
	refusal supervise.AdoptionRefusal
}

func (r *adoptionRefusals) tell(_ context.Context, waiting supervise.Claim, refusal supervise.AdoptionRefusal) (bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.told = append(r.told, adoptionRefusalTold{waiting: waiting, refusal: refusal})
	return true, nil
}

func (r *adoptionRefusals) all() []adoptionRefusalTold {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]adoptionRefusalTold(nil), r.told...)
}

// storedTask is the tester's held task as read_state shows it: the delivery the machine last wrote
// to the store, through the one reduction the state's claim views make of it
// (api.PendingTaskViewOf).
func (r *backgroundRig) storedTask() api.PendingTaskView {
	r.t.Helper()
	r.claims.mu.Lock()
	stored, held := r.claims.deliveries[r.tester]
	r.claims.mu.Unlock()
	if !held {
		r.t.Fatalf("the store holds no task of %s", r.tester)
	}
	return *api.PendingTaskViewOf(&stored)
}

// requireUnrefused fails a case where the tester's held task carries a refused send, on its record
// or told to the controller.
func (r *backgroundRig) requireUnrefused(refusals *adoptionRefusals, why string) {
	r.t.Helper()
	if view := r.storedTask(); view.SendFailures != 0 || view.LastSendError != "" {
		r.t.Fatalf("the tester's task as read_state shows it is %+v while %s, want no refused send", view, why)
	}
	if told := refusals.all(); len(told) != 0 {
		r.t.Fatalf("the controller was told %+v while %s, want nothing", told, why)
	}
}

// adoptionHolder is what holds the tester's task in a case of
// TestAPhaseTaskTheAdoptionGateHoldsPastWorkerBackgroundHoursIsRefusedAndTheControllerTold: the
// holding claim, the words its hold is named by (refuseHeldSend), and how the hold ends.
type adoptionHolder struct {
	token claim.Token
	hold  string
	end   func()
}

// An owed phase task the adoption gate holds gets a bound, worker_background_hours, counted from the
// task's first hold in this daemon. Past it, each decision that still holds the task refuses its
// send. The refusal goes on the task's record of failed sends, which read_state serves
// (api.PendingTaskView's sendFailures and lastSendError), and the record names the holder and what
// holds. The controller is told (Deps.AdoptionRefused) at the first refusal, again at each further
// bound, and again after the waiting claim is launched again, whoever holds. A suspend and a
// resume_agent bring no silence. The task stays owed, and it goes once nothing holds it.
//
// The three holds are the three seen in production: a holder's subagent still running; a
// planner's jobs that its wait tool waited on, still running after its turn ended; and a planner
// in one turn that does not end.
func TestAPhaseTaskTheAdoptionGateHoldsPastWorkerBackgroundHoursIsRefusedAndTheControllerTold(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	for _, tc := range []struct {
		name string
		hold func(*backgroundRig) adoptionHolder
	}{
		{name: "a holder's subagent", hold: func(rig *backgroundRig) adoptionHolder {
			launch := rig.writing.Claim().Generation
			rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
			return adoptionHolder{token: rig.implementer, hold: "subagent", end: func() {
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
			}}
		}},
		{name: "a planner's wait-tool jobs after its turn ended", hold: func(rig *backgroundRig) adoptionHolder {
			planner, planning := rig.ready(claim.RolePlanner, fake.NewConn())
			launch := planning.Claim().Generation
			if err := planning.Handle(rig.ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
				rig.t.Fatalf("the start of the planner's turn: %v", err)
			}
			rig.clock.advance(time.Minute)
			rig.reports.put(planner, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
			if err := planning.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: planner}); err != nil {
				rig.t.Fatalf("the end of the planner's turn: %v", err)
			}
			planning.Wait()
			rig.clock.advance(time.Minute)
			return adoptionHolder{token: planner, hold: "async-job", end: func() {
				rig.reports.put(planner, launch, supervise.ActivityReport{At: rig.clock.Now()})
			}}
		}},
		{name: "a planner in one endless turn", hold: func(rig *backgroundRig) adoptionHolder {
			planner, planning := rig.ready(claim.RolePlanner, fake.NewConn())
			launch := planning.Claim().Generation
			if err := planning.Handle(rig.ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
				rig.t.Fatalf("the start of the planner's turn: %v", err)
			}
			planning.Wait()
			return adoptionHolder{token: planner, hold: "with a turn or a send in flight", end: func() {
				rig.reports.put(planner, launch, supervise.ActivityReport{At: rig.clock.Now()})
				if err := planning.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: planner}); err != nil {
					rig.t.Fatalf("the end of the planner's turn: %v", err)
				}
				planning.Wait()
			}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusals := &adoptionRefusals{}
			rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
				d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
			})
			holder := tc.hold(rig)

			rig.deliverTesterTask()
			rig.requireHeld("the holder held the working copy")
			rig.requireUnrefused(refusals, "the hold was new")
			rig.clock.advance(bound - time.Second)
			rig.wake()
			rig.requireHeld("the holder held the working copy a second short of the bound")
			rig.requireUnrefused(refusals, "the hold was a second short of the bound")

			rig.clock.advance(time.Second)
			rig.wake()
			rig.requireHeld("the holder held the working copy at the bound")
			view := rig.storedTask()
			if view.SendFailures != 1 {
				t.Fatalf("sendFailures = %d at the bound, want the one refused send", view.SendFailures)
			}
			for _, want := range []string{string(holder.token), holder.hold, "worker_background_hours"} {
				if !strings.Contains(view.LastSendError, want) {
					t.Fatalf("lastSendError = %q at the bound, want it to name %q", view.LastSendError, want)
				}
			}
			told := refusals.all()
			if len(told) != 1 {
				t.Fatalf("the controller was told %+v at the bound, want one refusal", told)
			}
			first := told[0]
			if first.waiting.Token != rig.tester || first.refusal.DeliveryID != "outbox:2" || first.refusal.Holder != holder.token ||
				first.refusal.Phase != phase.Testing || first.refusal.Bound != bound || first.refusal.Age != bound || first.refusal.Period != 1 ||
				!strings.Contains(first.refusal.Hold, holder.hold) {
				t.Fatalf("the refusal told = %+v for %s, want outbox:2 of %s held by %s (%s) at its first bound of %v",
					first.refusal, first.waiting.Token, rig.tester, holder.token, holder.hold, bound)
			}

			// A later decision still refuses the send, but with the same holder, hold, bound and
			// launch nothing new is written on the task, logged or told.
			rig.clock.advance(time.Minute)
			rig.wake()
			rig.requireHeld("the holder still held the working copy past the bound")
			if view := rig.storedTask(); view.SendFailures != 1 {
				t.Fatalf("sendFailures = %d at a refusal that changed nothing, want the first refusal's 1", view.SendFailures)
			}
			if told := refusals.all(); len(told) != 1 {
				t.Fatalf("the controller was told %+v within the first bound, want the one refusal", told)
			}

			// The controller's suspend and resume_agent launch the tester again, and the ready's
			// send is refused at once: the bound still counts from the task's first hold, and the
			// new launch is written and told.
			testerLaunch := rig.waiting.Claim().Generation
			if err := rig.waiting.Handle(rig.ctx, supervise.RequestSuspend{Claim: rig.tester, By: supervise.SuspendedByController,
				Reason: "the controller suspends the waiting claim", Asked: true}); err != nil {
				t.Fatalf("the controller's suspend of the tester: %v", err)
			}
			rig.waiting.Wait()
			if c := rig.waiting.Claim(); c.State != supervise.StateSuspended {
				t.Fatalf("the tester is %s after the controller's suspend, want suspended", c.State)
			}
			if err := rig.waiting.Handle(rig.ctx, supervise.RequestResume{Claim: rig.tester, By: supervise.SuspendedByController}); err != nil {
				t.Fatalf("the controller's resume_agent of the tester: %v", err)
			}
			rig.waiting.Wait()
			if c := rig.waiting.Claim(); c.Generation == testerLaunch {
				t.Fatalf("the tester runs launch %d after the controller's resume_agent, want its next launch", c.Generation)
			}
			rig.sayReady(rig.tester, rig.waiting)
			rig.waiting.Wait()
			rig.requireHeld("the holder still held the working copy at the resumed tester's ready")
			if view := rig.storedTask(); view.SendFailures != 2 {
				t.Fatalf("sendFailures = %d at the resumed tester's ready, want 2", view.SendFailures)
			}
			told = refusals.all()
			if len(told) != 2 || told[1].waiting.Generation == testerLaunch || told[1].refusal.Holder != holder.token {
				t.Fatalf("the controller was told %+v after the tester's resume, want a second refusal of its new launch", told)
			}

			// A further bound is written and told again.
			rig.clock.advance(bound)
			rig.wake()
			if view := rig.storedTask(); view.SendFailures != 3 {
				t.Fatalf("sendFailures = %d at the second bound, want 3", view.SendFailures)
			}
			told = refusals.all()
			if len(told) != 3 || told[2].refusal.Period != 2 {
				t.Fatalf("the controller was told %+v at the second bound, want a third refusal, of period 2", told)
			}

			holder.end()
			rig.wake()
			rig.requireTesterSent("once the holder's hold ended")
		})
	}
}

// The control: a send held briefly by background work goes out when the work ends, with no refused
// send on the task's record and nothing told to the controller.
func TestAPhaseTaskHeldBrieflyByBackgroundWorkGoesWhenTheWorkEndsWithNoRefusal(t *testing.T) {
	t.Parallel()
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = 4*time.Hour, refusals.tell
	})
	launch := rig.writing.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})

	rig.deliverTesterTask()
	rig.requireHeld("the implementer's subagent ran")
	rig.clock.advance(time.Minute)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.wake()
	rig.requireTesterSent("once the implementer's subagent ended")
	rig.requireUnrefused(refusals, "the hold lasted a minute")
}

// The bound counts one hold, not the task's whole wait: a decision that finds nothing holding the
// working copy lets the task go, and a later hold of the same task starts the bound again. Here the
// gate lets the tester's task go after a minute's hold, the tester's own agent is in a turn of its
// own (the adoption asks it, and records it working instead of sending), and that turn lasts past
// the bound. When it ends, a new hold of the same task, the same delivery, is a new hold: it is not
// refused, and nothing is told, until it has itself lasted the bound.
func TestALaterHoldOfTheSameTaskStartsTheAdoptionGatesBoundAgain(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
	})
	launch, testerLaunch := rig.writing.Claim().Generation, rig.waiting.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.requireHeld("the implementer's subagent ran")

	// The subagent ends, and the gate lets the task go, into the tester's own turn.
	rig.clock.advance(time.Minute)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.testerConn.SetStreaming(true)
	rig.wake()
	rig.requireHeld("the tester's own agent was in a turn")
	if c := rig.waiting.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != "outbox:2" {
		t.Fatalf("the tester is %s holding %+v, want it recorded working with outbox:2 still pending", c.State, c.Pending)
	}

	// Its turn ends past the bound, and the implementer's next subagent holds the same task.
	rig.clock.advance(bound + time.Hour)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
	rig.reports.put(rig.tester, testerLaunch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.testerConn.SetStreaming(false)
	if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: rig.tester}); err != nil {
		t.Fatalf("the end of the tester's own turn: %v", err)
	}
	rig.waiting.Wait()
	rig.requireHeld("the implementer's next subagent ran")
	if c := rig.waiting.Claim(); c.Pending == nil || c.Pending.ID != "outbox:2" {
		t.Fatalf("the tester holds %+v, want outbox:2, the same task, still pending", c.Pending)
	}
	rig.requireUnrefused(refusals, "the second hold of the task had just begun")

	rig.clock.advance(bound)
	rig.wake()
	if view := rig.storedTask(); view.SendFailures != 1 {
		t.Fatalf("sendFailures = %d once the second hold lasted the bound, want the one refused send", view.SendFailures)
	}
	if told := refusals.all(); len(told) != 1 || told[0].refusal.Period != 1 || told[0].refusal.Age != bound {
		t.Fatalf("the controller was told %+v once the second hold lasted the bound, want one refusal of its first bound", told)
	}
}

// A controller's notice of a refused send that the store did not take fails no decision: the
// refusal is written on the task all the same, and the next refusal tells the notice again.
func TestAFailedNoticeOfARefusedSendFailsNoDecisionAndIsToldAgain(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	var mu sync.Mutex
	tries, failing := 0, true
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit = bound
		d.AdoptionRefused = func(context.Context, supervise.Claim, supervise.AdoptionRefusal) (bool, error) {
			mu.Lock()
			defer mu.Unlock()
			tries++
			if failing {
				return false, errors.New("the store took no notice")
			}
			return true, nil
		}
	})
	launch := rig.writing.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.clock.advance(bound)
	rig.wake()
	rig.requireHeld("the implementer's subagent ran past the bound")
	if view := rig.storedTask(); view.SendFailures != 1 || !strings.Contains(view.LastSendError, string(rig.implementer)) {
		t.Fatalf("the tester's task as read_state shows it is %+v after a refusal whose notice failed, want the refusal written", view)
	}
	mu.Lock()
	failing = false
	mu.Unlock()
	rig.clock.advance(time.Minute)
	rig.wake()
	mu.Lock()
	defer mu.Unlock()
	if tries != 2 {
		t.Fatalf("the controller's notice was tried %d times, want the failed try and one more at the next refusal", tries)
	}
}

// A daemon restart keeps the bound of a hold whose start the store records: the holder's report of
// running work (its time) or the holder's open turn (its start), no earlier than the task was
// queued. Here the hold begins with the task, the daemon restarts three hours in, and an hour after
// the restart the hold has lasted the bound: the send is refused, and the controller is told of a
// hold that began with the task, not with the restart. Before, the restart started the bound again,
// so a hold that spanned restarts closer together than the bound was never refused.
func TestARestartKeepsTheBoundOfAHoldTheStoreDates(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	for _, tc := range []struct {
		name string
		hold func(*backgroundRig) claim.Token
	}{
		{name: "a holder's subagent", hold: func(rig *backgroundRig) claim.Token {
			rig.reports.put(rig.implementer, rig.writing.Claim().Generation,
				supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
			return rig.implementer
		}},
		{name: "a planner in one endless turn", hold: func(rig *backgroundRig) claim.Token {
			planner, planning := rig.ready(claim.RolePlanner, fake.NewConn())
			if err := planning.Handle(rig.ctx, supervise.StreamTurnStart{Claim: planner}); err != nil {
				rig.t.Fatalf("the start of the planner's turn: %v", err)
			}
			planning.Wait()
			return planner
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusals := &adoptionRefusals{}
			rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
				d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
			})
			start := rig.clock.Now()
			holder := tc.hold(rig)
			rig.deliverTesterTask()
			rig.requireHeld("the holder held the working copy")
			rig.clock.advance(3 * time.Hour)
			rig.wake()
			rig.requireUnrefused(refusals, "three hours into the hold")

			rig.restart()
			rig.wake()
			rig.requireHeld("the holder still held the working copy after the restart")
			rig.requireUnrefused(refusals, "three hours into the hold, just after the restart")
			rig.clock.advance(time.Hour)
			rig.wake()
			rig.requireHeld("the holder still held the working copy four hours into the hold")
			if view := rig.storedTask(); view.SendFailures != 1 || !strings.Contains(view.LastSendError, string(holder)) {
				t.Fatalf("the tester's task as read_state shows it is %+v four hours into a hold the store dates, across a restart; want the refused send naming %s",
					view, holder)
			}
			if told := refusals.all(); len(told) != 1 || !told[0].refusal.FirstHeld.Equal(start) || told[0].refusal.Holder != holder {
				t.Fatalf("the controller was told %+v, want one refusal of a hold by %s that began at %s", told, holder, start)
			}
		})
	}
}

// The first decision a daemon makes on a task dates its hold by the store; a later hold of the same
// task in the same daemon starts at its own first decision, however old the report that holds it
// is. Here the task is let go into the tester's own turn after a minute, that turn lasts five hours,
// and then a report dated at the rig's start holds the task again: that is a new hold, not one of
// five hours.
func TestALaterHoldByAnOldReportStartsTheBoundAtItsFirstDecision(t *testing.T) {
	t.Parallel()
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = 4*time.Hour, refusals.tell
	})
	start := rig.clock.Now()
	launch, testerLaunch := rig.writing.Claim().Generation, rig.waiting.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.requireHeld("the implementer's subagent ran")
	rig.clock.advance(time.Minute)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.testerConn.SetStreaming(true)
	rig.wake()
	rig.requireHeld("the tester's own agent was in a turn")

	rig.clock.advance(5 * time.Hour)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}})
	rig.reports.put(rig.tester, testerLaunch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.testerConn.SetStreaming(false)
	if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: rig.tester}); err != nil {
		t.Fatalf("the end of the tester's own turn: %v", err)
	}
	rig.waiting.Wait()
	rig.requireHeld("the implementer's old report held the task again")
	rig.requireUnrefused(refusals, "the second hold had just begun")
}

// The bound counts only time the gate can vouch for. While the waiting claim's own agent is in a
// turn, no decision looks at the working copy, so a hold met when that turn ends is the same hold
// only where the store dates it from before the turn began. Here the implementer's subagent holds
// the tester's task, and then a message starts a turn of the tester's own agent that lasts four
// hours and two minutes. In the freed case the subagent ends a minute into that turn and the
// implementer starts a fresh turn a minute before it ends: other claims held the copy for two
// minutes in all, and the turn met at the end is a minute old, so nothing is refused (found by the
// pull request's deep review). In the held case the subagent runs throughout, and the send is
// refused, as held since the subagent's report.
func TestAHoldThatEndedInTheWaitingClaimsOwnTurnDoesNotCountTowardTheNextHold(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	for _, tc := range []struct {
		name  string
		freed bool
	}{
		{name: "freed in the turn", freed: true},
		{name: "held through the turn"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			refusals := &adoptionRefusals{}
			rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
				d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
			})
			start := rig.clock.Now()
			launch, testerLaunch := rig.writing.Claim().Generation, rig.waiting.Claim().Generation
			rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}})
			rig.deliverTesterTask()
			rig.requireHeld("the implementer's subagent ran")
			if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.tester}); err != nil {
				t.Fatalf("the start of the tester's own turn: %v", err)
			}
			rig.waiting.Wait()
			if c := rig.waiting.Claim(); c.State != supervise.StateWorking || c.Pending == nil || c.Pending.ID != "outbox:2" {
				t.Fatalf("the tester is %s holding %+v, want it working with outbox:2 still pending", c.State, c.Pending)
			}
			rig.clock.advance(time.Minute)
			if tc.freed {
				rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
			}
			rig.clock.advance(bound)
			if tc.freed {
				if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.implementer}); err != nil {
					t.Fatalf("the start of the implementer's fresh turn: %v", err)
				}
				rig.writing.Wait()
			}
			rig.clock.advance(time.Minute)
			rig.reports.put(rig.tester, testerLaunch, supervise.ActivityReport{At: rig.clock.Now()})
			if err := rig.waiting.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: rig.tester}); err != nil {
				t.Fatalf("the end of the tester's own turn: %v", err)
			}
			rig.waiting.Wait()
			rig.requireHeld("another claim held the copy at the end of the tester's own turn")
			if tc.freed {
				rig.requireUnrefused(refusals, "other claims held the copy two minutes in all, the last of them a minute-old turn")
				return
			}
			if view := rig.storedTask(); view.SendFailures != 1 {
				t.Fatalf("sendFailures = %d after the subagent held through the tester's own turn, want 1", view.SendFailures)
			}
			if told := refusals.all(); len(told) != 1 || !told[0].refusal.FirstHeld.Equal(start) {
				t.Fatalf("the controller was told %+v after the subagent held through the tester's own turn, want one refusal of a hold since %s", told, start)
			}
		})
	}
}

// The controller's suspend and resume_agent relaunch the waiting claim, and no decision looks at
// the working copy between. A hold that ended while the claim was suspended does not count toward
// the hold met at the resumed claim's ready: here the subagent ends at the suspend, the copy is
// free for four hours, and the implementer's turn met at the ready is a minute old, so nothing is
// refused (found by the pull request's deep review). A hold that runs across the suspension is
// still refused at once, as the main test of the bound holds.
func TestAHoldThatEndedDuringASuspensionDoesNotCountAfterTheResume(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
	})
	launch := rig.writing.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.clock.advance(time.Hour)
	rig.wake()
	rig.requireHeld("the subagent ran an hour")
	if err := rig.waiting.Handle(rig.ctx, supervise.RequestSuspend{Claim: rig.tester, By: supervise.SuspendedByController,
		Reason: "the controller suspends the waiting claim", Asked: true}); err != nil {
		t.Fatalf("the controller's suspend of the tester: %v", err)
	}
	rig.waiting.Wait()
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
	rig.wake()
	rig.clock.advance(bound)
	if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.implementer}); err != nil {
		t.Fatalf("the start of the implementer's fresh turn: %v", err)
	}
	rig.writing.Wait()
	rig.clock.advance(time.Minute)
	if err := rig.waiting.Handle(rig.ctx, supervise.RequestResume{Claim: rig.tester, By: supervise.SuspendedByController}); err != nil {
		t.Fatalf("the controller's resume_agent of the tester: %v", err)
	}
	rig.waiting.Wait()
	rig.sayReady(rig.tester, rig.waiting)
	rig.waiting.Wait()
	rig.requireHeld("the implementer's minute-old turn held the copy at the resumed tester's ready")
	rig.requireUnrefused(refusals, "the hold met at the resumed ready was a minute old, after four free hours")
}

// While the waiting claim stays idle in one launch, the gate decides at every sweep, and holds that
// follow one another between two decisions are one hold: the gate never saw the copy free. Here the
// implementer's subagent holds the tester's task from the start, and two hours in it ends and the
// implementer starts a turn before the next decision. Four hours after the start the send is
// refused, as held since the subagent's report. Dating the turn anew because it began after the
// last decision would start the bound again at each change of what holds, and a holder that
// alternates jobs and turns would hold the task with no refusal, as before this change.
func TestAHolderThatTurnsFromBackgroundWorkToATurnBetweenDecisionsKeepsTheBound(t *testing.T) {
	t.Parallel()
	const bound = 4 * time.Hour
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = bound, refusals.tell
	})
	start := rig.clock.Now()
	launch := rig.writing.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.clock.advance(2*time.Hour - 30*time.Second)
	rig.wake()
	rig.requireHeld("the subagent ran two hours")
	rig.clock.advance(30 * time.Second)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now()})
	if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.implementer}); err != nil {
		t.Fatalf("the start of the implementer's turn: %v", err)
	}
	rig.writing.Wait()
	rig.clock.advance(30 * time.Second)
	rig.wake()
	rig.requireHeld("the implementer's turn held the copy")
	rig.requireUnrefused(refusals, "the hold had lasted two hours")
	rig.clock.advance(2*time.Hour - 30*time.Second)
	rig.wake()
	rig.requireHeld("the implementer's turn still held the copy four hours after the start")
	if told := refusals.all(); len(told) != 1 || !told[0].refusal.FirstHeld.Equal(start) {
		t.Fatalf("the controller was told %+v four hours into holds no decision saw end, want one refusal of a hold since %s", told, start)
	}
}

// A hold that never lets go, watched by a sweep every ten minutes, whose holder's background jobs
// change every hour: a new report, still running, read five minutes after a sweep. The copy is
// never free, so the send is refused at the bound, counted from the first report (the pull
// request's review: dating each new report anew would never refuse it).
func TestAHoldWhoseReportsChangeWhileTheCopyStaysHeldIsRefusedAtTheBound(t *testing.T) {
	t.Parallel()
	refusals := &adoptionRefusals{}
	rig := newBackgroundRigWith(t, func(d *supervise.Deps) {
		d.AdoptionBackgroundLimit, d.AdoptionRefused = 4*time.Hour, refusals.tell
	})
	start := rig.clock.Now()
	launch := rig.writing.Claim().Generation
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: start, Background: true, Kinds: []string{"subagent"}})
	rig.deliverTesterTask()
	rig.requireHeld("the implementer's subagent ran")
	for hour := 1; hour <= 4; hour++ {
		for range 5 {
			rig.clock.advance(10 * time.Minute)
			rig.wake()
		}
		rig.clock.advance(5 * time.Minute)
		kinds := []string{"subagent"}
		if hour%2 == 1 {
			kinds = []string{"async-job", "subagent"}
		}
		rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: kinds})
		rig.clock.advance(5 * time.Minute)
		rig.wake()
	}
	rig.requireHeld("the implementer's jobs ran throughout")
	if told := refusals.all(); len(told) != 1 || !told[0].refusal.FirstHeld.Equal(start) {
		t.Fatalf("the controller was told %+v after four hours in which the copy was never free, want one refusal of a hold since %s", told, start)
	}
}
