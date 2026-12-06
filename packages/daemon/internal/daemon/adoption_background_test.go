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

// backgroundStart is where the clock of a test of the background read stands when its claims are
// made.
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

// launchReportKey names one launch of one claim.
type launchReportKey struct {
	token      claim.Token
	generation uint64
}

// put records r as the newest report of token's launch at generation.
func (l *launchReports) put(token claim.Token, generation uint64, r supervise.ActivityReport) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.reports == nil {
		l.reports = map[launchReportKey]supervise.ActivityReport{}
	}
	l.reports[launchReportKey{token: token, generation: generation}] = r
}

// read is Deps.ClaimActivity over the record.
func (l *launchReports) read(_ context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r, held := l.reports[launchReportKey{token: token, generation: generation}]
	return r, held, nil
}

// errRelaunchRefused is what relaunchRefusingStore answers every launch's lifecycle check with
// once it refuses.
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

// backgroundRig is an issueRig whose supervisor reads background work as the daemon does
// (claimBackgroundWork), over a record of launch reports the test writes and on a held clock that
// dates each turn, with the issue's implementer and tester ready.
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

// sayReady walks token's claim to ready at the launch it runs now: its agent registers the role's
// session at that launch and says it is ready. ready calls it for a claim's first launch.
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

// findGone has the runtime report the process token records gone, as its sweep does. A relaunch
// the store refuses leaves the claim over that dead process, and the refusal is the decision's
// error.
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

// restart is a second daemon over the rig's claim store, runtime, connections and launch reports:
// the first one's machines stop, and new ones are built from the claims the store holds, as a
// store keeps them (supervise.StoredClaim), with nothing of the first one's memory
// (supervisor.restore).
func (r *backgroundRig) restart() {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", r.t.TempDir(), quietLogger())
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
	r.adoptionsBefore = r.adoptions()
	if err := r.waiting.Handle(r.ctx, supervise.RequestDeliver{Claim: r.tester, Task: "test the branch", ID: "outbox:2",
		Phase: phase.Testing, Generation: 1}); err != nil {
		r.t.Fatalf("deliver the tester's task: %v", err)
	}
	r.waiting.Wait()
}

// wake tells the tester's machine that a turn ended elsewhere on its issue, as the daemon's
// wakeIssue posts it, and waits for the send it may start.
func (r *backgroundRig) wake() {
	r.t.Helper()
	if err := r.waiting.Handle(r.ctx, supervise.IssueTurnEnded{Claim: r.tester}); err != nil {
		r.t.Fatalf("wake %s: %v", r.tester, err)
	}
	r.waiting.Wait()
}

// requireHeld fails the test if the tester was prompted, or if any working copy was adopted since
// its task was delivered, while what holds its task (why) stood.
func (r *backgroundRig) requireHeld(why string) {
	r.t.Helper()
	if prompts := r.testerConn.Prompts(); len(prompts) != 0 {
		r.t.Fatalf("the tester was prompted %+v while %s; want its task held", prompts, why)
	}
	if got := r.adoptions(); got != r.adoptionsBefore {
		r.t.Fatalf("adoptions = %d while %s, want the %d made before it", got, why, r.adoptionsBefore)
	}
}

// requireTesterSent fails the test unless the tester was prompted with its own task once, behind
// one adoption since its task was delivered, under the tester's App.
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
				// Its last turn ended 3 s ago, inside that turn's grace, but before this launch's ready.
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

// A report stands while its launch's process may run, and no longer: a claim whose recorded
// process the runtime reported gone runs no job, whatever that process's last report named, and
// the store keeps that report until the relaunch is written (claimBackgroundWork). A lifecycle that
// refuses the relaunch leaves the claim over its dead process, read as gone (Claim.ProcessGone)
// with its death charged (Claim.DeathCharged). A restart forgets the first and keeps the second, so
// the restarted row is read for the charge alone. A relaunch that runs is another launch, and the
// record is read at the launch the claim runs now, which has reported nothing.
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
