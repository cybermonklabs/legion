package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var backgroundStart = time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC)

// launchReports is the record of activity reports the daemon reads (Deps.ClaimActivity), kept as
// the store keeps it: one report per launch, under the claim's token and the generation of the
// launch that sent it, since the store writes a report onto the launch it names and onto no other
// (store.PutClaimActivity). A read of a launch that has sent nothing, the claim's next launch
// among them, answers no report. A report read before the one recorded is dropped, as the store
// drops it, and a read answers the error failReads set while it stands.
type launchReports struct {
	mu      sync.Mutex
	reports map[launchReportKey]supervise.ActivityReport
	failed  error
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
	key := launchReportKey{token: token, generation: generation}
	if held, ok := l.reports[key]; ok && held.At.After(r.At) {
		return
	}
	l.reports[key] = r
}

func (l *launchReports) read(_ context.Context, token claim.Token, generation uint64) (supervise.ActivityReport, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failed != nil {
		return supervise.ActivityReport{}, false, l.failed
	}
	r, held := l.reports[launchReportKey{token: token, generation: generation}]
	return r, held, nil
}

// failReads has every read answer err until it is called again with nil.
func (l *launchReports) failReads(err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.failed = err
}

var errRelaunchRefused = errors.New("the tree's lifecycle refuses the launch")

// relaunchRefusingStore is outboxClaimStore whose lifecycle check refuses every launch once
// refuseRelaunches is called, as a tree lifecycle that will not have the claim launched does
// (supervise's checkLaunch). A claim whose process the runtime found gone then stays over that
// dead process, which still records its launch's generation (supervise's relaunchRefused). Its
// read of a claim's row answers the error failReads set, as a store that cannot be reached does.
type relaunchRefusingStore struct {
	*outboxClaimStore
	refuseMu sync.Mutex
	refusing bool
	readErr  error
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

// failReads has every read of a claim's row answer err until it is called again with nil.
func (s *relaunchRefusingStore) failReads(err error) {
	s.refuseMu.Lock()
	defer s.refuseMu.Unlock()
	s.readErr = err
}

func (s *relaunchRefusingStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	s.refuseMu.Lock()
	err := s.readErr
	s.refuseMu.Unlock()
	if err != nil {
		return supervise.Claim{}, false, err
	}
	return s.outboxClaimStore.ReadClaim(ctx, token)
}

// stored is every claim the store holds with its pending delivery, as a daemon start reads them
// (store.Store.Claims), but those of gone, which no row holds any more.
func (s *relaunchRefusingStore) stored(gone ...claim.Token) []supervise.Claim {
	s.mu.Lock()
	defer s.mu.Unlock()
	claims := make([]supervise.Claim, 0, len(s.claims))
	for token, c := range s.claims {
		if slices.Contains(gone, token) {
			continue
		}
		c = supervise.StoredClaim(c)
		if d, ok := s.deliveries[token]; ok {
			c.Pending = &d
		}
		claims = append(claims, c)
	}
	return claims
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
	// logs is the supervisor's own log, as JSON lines (linesOf).
	logs *testlog.Buffer
	// pause is the open pause of the project the machines read (Deps.Paused), 0 while it runs.
	pause atomic.Int64
	// fed is every event a claim's feed handed its machine (supervisor.beforeDecision), and
	// notices every holder's notice a machine asked for (Deps.BackgroundHoldNotice).
	mu      sync.Mutex
	fed     []fedEvent
	notices []supervise.BackgroundHoldNotice
}

// fedEvent is one event a claim's feed handed its machine.
type fedEvent struct {
	claim claim.Token
	ev    supervise.Event
}

func newBackgroundRig(t *testing.T) *backgroundRig {
	t.Helper()
	r := &backgroundRig{issueRig: newIssueRig(t), clock: &heldClock{at: backgroundStart}, reports: &launchReports{},
		claims: &relaunchRefusingStore{outboxClaimStore: &outboxClaimStore{}}, testerConn: fake.NewConn(), logs: &testlog.Buffer{}}
	// A machine takes its Deps when it is made, so they are set before any claim is, and so are
	// the supervisor's log and its hook before each decision of a feed.
	r.sup.deps.Store, r.sup.deps.Clock, r.sup.deps.ClaimActivity = r.claims, r.clock, r.reports.read
	r.sup.deps.IssueBackgroundWork, r.sup.deps.BackgroundLaunchEnded = r.sup.claimBackgroundWork, r.sup.backgroundLaunchEnded
	r.sup.deps.Paused = func() (int64, bool) {
		pause := r.pause.Load()
		return pause, pause > 0
	}
	r.sup.deps.BackgroundHoldNotice = r.notice
	r.sup.log = slog.New(slog.NewJSONHandler(r.logs, nil))
	r.sup.beforeDecision = r.feed
	r.implementer, r.writing = r.ready(claim.RoleImplementer, fake.NewConn())
	r.tester, r.waiting = r.ready(claim.RoleTester, r.testerConn)
	return r
}

// notice is Deps.BackgroundHoldNotice as the outbox answers it: queued every time, written the
// first time an episode is asked for (plan.backgroundHoldNotice's once-only key).
func (r *backgroundRig) notice(_ context.Context, _ supervise.Claim, notice supervise.BackgroundHoldNotice) (bool, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	written := !slices.ContainsFunc(r.notices, func(n supervise.BackgroundHoldNotice) bool { return n.Episode == notice.Episode })
	r.notices = append(r.notices, notice)
	return true, written, nil
}

func (r *backgroundRig) feed(token claim.Token, ev supervise.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fed = append(r.fed, fedEvent{claim: token, ev: ev})
}

// fedSince is every event the feeds handed a machine after the first mark of them.
func (r *backgroundRig) fedSince(mark int) []fedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.fed[mark:])
}

func (r *backgroundRig) fedCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.fed)
}

func (r *backgroundRig) noticesAsked() []supervise.BackgroundHoldNotice {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.notices)
}

// settle waits until the machine of each of tokens has decided every event put on its inbox so
// far (supervisor.drained), and the send any of those decisions started. It posts nothing and
// wakes no claim; its one bound is the test binary's deadline (testwait.Receive).
func (r *backgroundRig) settle(tokens ...claim.Token) {
	r.t.Helper()
	for _, token := range tokens {
		done := make(chan struct{})
		r.sup.drained(token, done)
		testwait.Receive(r.t, "the decisions of the events on "+string(token)+"'s inbox", done)
		if m, ok := r.sup.Machine(token); ok {
			m.Wait()
		}
	}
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
	r.reboot()
	var implementer, tester bool
	r.writing, implementer = r.sup.Machine(r.implementer)
	r.waiting, tester = r.sup.Machine(r.tester)
	if !implementer || !tester {
		r.t.Fatalf("the restart supervises the implementer %v and the tester %v, want both", implementer, tester)
	}
}

// reboot is a daemon restart over the claims the store holds, with their pending deliveries, but
// those of gone, which no row holds any more: the supervisor stops, and a new one restores each
// claim (supervisor.restore) with the rig's deps, log and feed hook.
func (r *backgroundRig) reboot(gone ...claim.Token) {
	r.t.Helper()
	r.sup.stop()
	sup := newSupervisor(r.ctx, nil, "legion", r.t.TempDir(), r.sup.log)
	sup.deps = r.sup.deps
	sup.deps.IssueInTurn, sup.deps.IssueBackgroundWork = sup.claimInTurn, sup.claimBackgroundWork
	sup.deps.BackgroundLaunchEnded = sup.backgroundLaunchEnded
	sup.beforeDecision = r.sup.beforeDecision
	r.t.Cleanup(sup.stop)
	if _, err := sup.restore(r.ctx, r.claims.stored(gone...)); err != nil {
		r.t.Fatalf("restore: %v", err)
	}
	r.sup = sup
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
