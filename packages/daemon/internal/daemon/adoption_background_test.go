package daemon

import (
	"context"
	"errors"
	"fmt"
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
	r := &backgroundRig{issueRig: newIssueRig(t), clock: &heldClock{at: backgroundStart}, reports: &launchReports{},
		claims: &relaunchRefusingStore{outboxClaimStore: &outboxClaimStore{}}, testerConn: fake.NewConn()}
	// A machine takes its Deps when it is made, so they are set before any claim is.
	r.sup.deps.Store, r.sup.deps.Clock, r.sup.deps.ClaimActivity = r.claims, r.clock, r.reports.read
	r.sup.deps.IssueBackgroundWork = r.sup.claimBackgroundWork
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

func (r *backgroundRig) restart() {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	sup.deps.IssueInTurn, sup.deps.IssueBackgroundWork = sup.claimInTurn, sup.claimBackgroundWork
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

// The daemon answers supervise's Deps.IssueBackgroundWork from the adopting claim's own report
// alone (claimBackgroundWork). A report of the tester's own background work running holds its
// phase task, adopting and sending nothing, until a later report of the same launch says nothing
// runs; the next trigger then adopts and sends the task. The report holds whatever turns its claim
// took after it was read: an Oh My Pi pane sends nothing new while its set of jobs is unchanged, so
// a turn an Envoy message starts after the job's report moves the claim's last turn past that
// report, and nothing replaces it. That later turn ends an hour before the task arrives, so the
// hold is not the grace a turn's end gets. The implementer's report of its own job running, with
// or without a later turn, holds nothing of the tester's: the task goes at once.
func TestAPhaseTaskWaitsForTheBackgroundWorkOfItsOwnClaimAlone(t *testing.T) {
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
			if tc.holder != claim.RoleTester {
				rig.requireTesterSent("beside the implementer's job, which holds no other claim's phase task")
				return
			}
			rig.requireHeld("the tester's own job still ran")

			rig.clock.advance(time.Minute)
			rig.reports.put(holder, launch, supervise.ActivityReport{At: rig.clock.Now()})
			rig.wake()
			rig.requireTesterSent("once the job's session reported nothing running")
		})
	}
}

// A turn that has just ended may have started a job its session has not reported yet: an Oh My Pi
// pane reports a job at its next reading of its jobs, up to 5 s on. So a claim whose own turn of
// the launch it runs ended less than turnEndReportGrace ago holds its phase task's adoption until a
// report read at or after that turn's settle comes, or the grace runs out (awaitsTurnReport). The
// settle is the turn's end less turnEndReportBound, and no earlier than the turn's start. A report
// read inside the turn before it, as a reminder's reading sends one, says nothing of a job the turn
// started last, and one read before a turn shorter than that bound is no report of the turn. A
// report read within the bound of the end is the end's own, and holds nothing. Another claim's
// turn that has just ended owes the tester's task no report, since that claim's background work
// holds nothing of it (claimBackgroundWork): the task goes at once.
//
// In each case ahead is how long before the turn's end the turn's session read that nothing runs,
// and no report for zero; other is whether the turn is the implementer's rather than the tester's
// own; sent is whether the task goes at once; and reported is whether the turn's own report then
// comes within the grace, else the grace runs out.
func TestAPhaseTaskWaitsOutTheReportOfItsOwnTurnThatHasJustEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		turn     time.Duration
		ahead    time.Duration
		other    bool
		sent     bool
		reported bool
	}{
		{name: "no report, and the grace runs out", turn: time.Minute},
		{name: "a report from just before a turn shorter than the end's bound, and the grace runs out", turn: time.Second, ahead: 2 * time.Second},
		{name: "a report from inside the turn, and the grace runs out", turn: time.Minute, ahead: 30 * time.Second},
		{name: "a report within the end's bound", turn: time.Minute, ahead: 2 * time.Second, sent: true},
		{name: "no report, and the turn's own report comes", turn: time.Minute, reported: true},
		{name: "the implementer's turn, with no report", turn: time.Minute, other: true, sent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBackgroundRig(t)
			token, turning := rig.tester, rig.waiting
			if tc.other {
				token, turning = rig.implementer, rig.writing
			}
			launch := turning.Claim().Generation
			rig.clock.advance(time.Minute)
			rig.takeTurn(token, turning, tc.turn)
			if tc.ahead > 0 {
				end := turning.Claim().LastTurnEnd
				rig.reports.put(token, launch, supervise.ActivityReport{At: end.Add(-tc.ahead)})
			}
			rig.clock.advance(time.Second)

			rig.deliverTesterTask()
			if tc.sent {
				rig.requireTesterSent(fmt.Sprintf("beside the end of %s's turn", token))
				return
			}
			rig.requireHeld("the tester's own turn had just ended with no report of it")

			if tc.reported {
				rig.reports.put(token, launch, supervise.ActivityReport{At: rig.clock.Now()})
			} else {
				// 16 s after the turn's end: past the grace, 13 s from that end (turnEndReportGrace).
				rig.clock.advance(15 * time.Second)
			}
			rig.wake()
			rig.requireTesterSent("once the tester's own turn was reported or its grace ran out")
		})
	}
}

// Background work goes on in the working copy of the task whose turn started it after that task
// retired, and a claim's jobs can run for hours while its turns come and go, so the daemon's
// answer to which claim holds an adoption on background work (claimBackgroundWork) never names a
// claim other than the adopting one, whatever copy that claim's agent may work in. The
// implementer's turn of task a, in the issue's own working copy, has ended and its task retired: a
// report of its job running, and the report its turn's end is owed, each hold neither the tester's
// task of that copy nor its task of task b's copy, beside it; nor does a job of an implementer
// whose copy its machine does not know, as one that has taken no phase task.
func TestAnotherClaimsBackgroundWorkHoldsNoPhaseTaskOfAnyWorkingCopy(t *testing.T) {
	t.Parallel()
	const taskB = "legion/LEGION-209.b"
	for _, tc := range []struct {
		name   string
		tookA  bool
		job    bool
		branch string
	}{
		{name: "a job of task a's, beside task b's copy", tookA: true, job: true, branch: taskB},
		{name: "a job of task a's, under task a's copy", tookA: true, job: true},
		{name: "the report task a's turn is owed, beside task b's copy", tookA: true, branch: taskB},
		{name: "the report task a's turn is owed, under task a's copy", tookA: true},
		{name: "a job of an agent in no copy its machine knows, beside task b's copy", job: true, branch: taskB},
		{name: "a job of an agent in no copy its machine knows, under the issue's copy", job: true},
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
			rig.requireTesterSent("beside the implementer's background work")
			if made := rig.rt.CallsOf("AdoptWorkingCopy"); tc.branch != "" && made[rig.adoptionsBefore].Branch != tc.branch {
				t.Fatalf("the tester adopted %q, want %q", made[rig.adoptionsBefore].Branch, tc.branch)
			}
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

// A review role — the reviewer, or a review role the issue's plan defines — works in the issue's one
// workspace, as every role does, so its turn holds a writer's adoption of that working copy,
// whatever launch it records (supervise.Claim.ReviewLaunchGeneration), and its background job
// holds nothing (claimBackgroundWork). While the review role is in a turn and no claim of the issue
// has sent an activity report, the tester's phase task waits, across a wake a minute later. Each
// launch= case is a review claim restored working at that launch: it reports a job running and
// ends its turn, and a minute on, past the grace a turn's end gets (turnEndReportGrace), the next
// wake sends the task with the job still running. Each started-turn case is a review claim walked
// to ready that starts a turn: the turn's end goes through the daemon's feed, and the daemon's own
// wake of the issue's other claims at that end (wakeIssue) sends the task, with no wake from the
// test.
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
				if got, holds := rig.sup.claimInTurn(adoption); !holds || got != token {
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
				// minute on, past turnEndReportGrace, the job holds nothing of the tester's task.
				rig.reports.put(token, generation, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})
				if err := holder.Handle(rig.ctx, supervise.StreamTurnEnd{Claim: token}); err != nil {
					t.Fatalf("the end of the %s's turn: %v", role, err)
				}
				holder.Wait()
				rig.clock.advance(time.Minute)
				if got, err := rig.sup.claimBackgroundWork(rig.ctx, adoption); err != nil || got.Holder != "" {
					t.Errorf("background holder = %+v, %v a minute after the %s's turn ended with its job running, want none", got, err, role)
				}
				rig.wake()
				rig.requireTesterSent(fmt.Sprintf("after the %s ended its turn, its background job still running", role))
			})
		}
	}
}

// An architect's live turn holds no other claim's adoption (claimInTurn), and neither does its
// background work (claimBackgroundWork): the tester's task goes at once beside an architect in a
// turn with a subagent running, and the architect's turn stays open.
func TestAnArchitectsBackgroundWorkHoldsNoPhaseTask(t *testing.T) {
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
	rig.requireTesterSent("beside the architect's turn and its subagent")
	if view := overseeing.View(); view.State != supervise.StateWorking {
		t.Fatalf("the architect is %s after the tester adopted, want its turn still open", view.State)
	}
}

// A phase task that waits for another claim's turn goes when that turn ends, though that claim
// still reports a background job running. The tester's task waits while the implementer is in a
// turn. The end of that turn, posted to the implementer's feed as the daemon's stream posts it,
// wakes the issue's other claims once the implementer has recorded it (wakeIssue): the tester then
// adopts the working copy and is sent its task, once, with the implementer's job still reported
// running. Held for that job as well, the task had no moment to go while the implementer took turn
// after turn and its job ran on.
func TestAPhaseTaskGoesWhenAnotherClaimsTurnEndsThoughItsJobRuns(t *testing.T) {
	t.Parallel()
	rig := newBackgroundRig(t)
	launch := rig.writing.Claim().Generation
	if err := rig.writing.Handle(rig.ctx, supervise.StreamTurnStart{Claim: rig.implementer}); err != nil {
		t.Fatalf("the start of the implementer's turn: %v", err)
	}
	rig.writing.Wait()
	rig.clock.advance(time.Minute)
	rig.reports.put(rig.implementer, launch, supervise.ActivityReport{At: rig.clock.Now(), Background: true, Kinds: []string{"async-job"}})

	rig.deliverTesterTask()
	rig.requireHeld("the implementer was in a turn")

	rig.clock.advance(time.Minute)
	if !rig.sup.post(rig.implementer, supervise.StreamTurnEnd{Claim: rig.implementer}) {
		t.Fatal("the daemon took no end of the implementer's turn")
	}
	testwait.WithinPolling(t, 10*time.Second, 50*time.Millisecond,
		"the tester's task, sent by the daemon's own wake at the end of the implementer's turn",
		func() bool { return len(rig.testerConn.Prompts()) > 0 })
	rig.requireTesterSent("once the implementer's turn ended, its job still running")
	rig.wake()
	rig.requireTesterSent("after one more wake, which sends nothing again")
}
