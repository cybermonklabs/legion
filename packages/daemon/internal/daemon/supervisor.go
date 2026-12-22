package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

var _ api.Supervisor = (*supervisor)(nil)

// supervisor is the daemon's claims: one machine per claim, each fed its events on a goroutine of
// its own. A machine holds its lock through the runtime call a decision makes — a stop waits out
// its grace — so one claim's stop must never hold another claim's hello.
type supervisor struct {
	// ctx is the machines' own work: their timers, their sends, and every event fed to them.
	ctx  context.Context
	deps supervise.Deps
	// reviewHolds is the supervision's record of the deliveries held for review roles
	// (reviewRolePods), whose waits deps.DeliveryWaits is: the outbox ends the hold of one of its
	// rows there when that row ends undelivered (outbox.releaseReviewHold). Nil holds nothing.
	reviewHolds     *reviewRolePods
	store           *store.Store
	project         string
	dispatchProject string
	stateDir        string
	log             *slog.Logger
	// restored closes once every stored claim has its machine and the boot has replayed their
	// terminal facts: a hello waits for it, so a shim reconnecting across a restart is admitted by a
	// claim already supervised, and the boot settles with no hello's traffic beside it. Nothing that
	// waits for a worker to reach the daemon may run before it closes: the boot's relaunches run after
	// it (supervision.start), since a relaunched worker's hello would wait for the relaunch itself.
	restored chan struct{}
	// durableState is the one callback every machine of this supervisor reports its durable
	// transitions to (supervise.Machine.OnDurableState): ready, working and failed.
	durableState func(supervise.Claim, supervise.ClaimState)
	// beforeDecision is overrides.beforeDecision, run on a claim's feed before its machine decides
	// each event (add); nil runs nothing. It is set before the first machine is added.
	beforeDecision func(claim.Token, supervise.Event)
	// claimCall makes the context of one dependency call of the boot's claim steps that the
	// supervisor makes, named call, and its cancel: each write restore makes. newSupervisor gives it
	// the production bound, bootCallBound, reported to no one (a zero plan's claimCall), and
	// openSupervision sets the plan's (plan.claimCall).
	claimCall func(ctx context.Context, call string) (context.Context, context.CancelFunc)
	// finals is each write of a launch's final totals (supervision.keepFinal), which a fact's read
	// of its agents' totals waits for (workflowRuntime.readTotals).
	finals pendingFinals
	// streamPassed is the worker stream's Pass (stream.Listener.Pass): a fact's read asks it to
	// learn that the pump has taken every frame a connection that is gone sent. nil, in a supervisor
	// a test builds with no stream, asks nothing.
	streamPassed func() <-chan struct{}
	// pumping says the stream's pump runs (supervision.start sets it as it starts the pump). Only
	// the pump answers a pass mark, so a fact's read asks for none before it: the boot's replay of
	// terminal facts runs before the pump starts, and a mark asked then would hold each replayed
	// fact to its bound.
	pumping atomic.Bool
	// bootReconciled is the boot's proof that no process runs for a launch the previous daemon
	// left unfinished: set once, when reconcileBootOrphans succeeds, before the boot's first
	// release of such a launch, and never cleared. Every machine reads it
	// (supervise.Deps.BootReconciled).
	bootReconciled atomic.Bool

	mu               sync.RWMutex
	stopped          bool
	keepOverMachines bool // parity tests only; set before supervision starts
	feeding          sync.WaitGroup
	// members contains only machines still supervised.
	members sync.Map
	// all is a copy-on-write snapshot of supervised machines, in creation order.
	all atomic.Pointer[[]*supervise.Machine]
	// loading serializes a token's store read or admission without holding mu over I/O.
	loading map[claim.Token]chan struct{}
	// overMoves counts the moves of an issue's over mark the supervisor took (takeOverMove), under
	// mu. A load (acquire) reads it before its store read or admission and again as it adds its
	// machine: a move between the two found no member to tell, and the read may hold the mark from
	// before it, so the machine it adds rereads its mark (supervise.OverMoved).
	overMoves uint64
}

// member is one claim's machine, its event queue, and its lookup pins.
type member struct {
	token   claim.Token
	machine *supervise.Machine
	inbox   *inbox
	pins    int // protected by supervisor.mu
}

func newSupervisor(ctx context.Context, st *store.Store, project, dispatchProject, stateDir string, log *slog.Logger) *supervisor {
	return &supervisor{
		ctx: ctx, store: st, project: project, dispatchProject: dispatchProject, stateDir: stateDir, log: log,
		restored:  make(chan struct{}),
		claimCall: plan{}.claimCall,
	}
}

// supervisedMember is token's member, if the daemon supervises its claim.
func (s *supervisor) supervisedMember(token claim.Token) (*member, bool) {
	held, ok := s.members.Load(token)
	if !ok {
		return nil, false
	}
	return held.(*member), true
}

// everyMember yields each member with its claim's token, in no order, until yield answers false.
func (s *supervisor) everyMember(yield func(claim.Token, *member) bool) {
	s.members.Range(func(token, held any) bool {
		return yield(token.(claim.Token), held.(*member))
	})
}

// Machine is the claim's machine, if the daemon supervises the claim.
func (s *supervisor) Machine(token claim.Token) (*supervise.Machine, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.supervisedMachine(token)
}

// OnDurableState applies one durable-state callback to every current and future machine.
func (s *supervisor) OnDurableState(callback func(supervise.Claim, supervise.ClaimState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durableState = callback
	for _, member := range s.everyMember {
		member.machine.OnDurableState(callback)
	}
}

// Create returns a pinned existing machine, or admits and pins a new one. The caller releases the pin.
func (s *supervisor) Create(ctx context.Context, c supervise.Claim, rolePrompt string) (*supervise.Machine, func(), bool, error) {
	m, release, _, created, err := s.acquire(ctx, c.Token, &c, rolePrompt)
	return m, release, created, err
}

// MachineOf pins a supervised machine or reconstructs it from this project's stored claim. Once the
// daemon is stopping it still pins a machine it holds in memory, which a decision begun before the
// stop goes on deciding (an operator's close stops the tree's other claims over their connections),
// and builds none.
func (s *supervisor) MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error) {
	m, release, found, _, err := s.acquire(ctx, token, nil, "")
	return m, release, found, err
}

// acquire shares one token's read or admission between Create and MachineOf.
func (s *supervisor) acquire(ctx context.Context, token claim.Token, create *supervise.Claim, rolePrompt string) (*supervise.Machine, func(), bool, bool, error) {
	for {
		s.mu.Lock()
		held, ok := s.supervisedMember(token)
		if s.stopped && (create != nil || !ok) {
			s.mu.Unlock()
			return nil, nil, false, false, errors.New("the daemon is stopping")
		}
		if ok {
			release := s.pinLocked(token, held)
			s.mu.Unlock()
			return held.machine, release, true, false, nil
		}
		if ready := s.loading[token]; ready != nil {
			s.mu.Unlock()
			select {
			case <-ready:
				continue
			case <-ctx.Done():
				return nil, nil, false, false, ctx.Err()
			}
		}
		if s.loading == nil {
			s.loading = make(map[claim.Token]chan struct{})
		}
		ready := make(chan struct{})
		s.loading[token] = ready
		moves := s.overMoves
		s.mu.Unlock()

		var c supervise.Claim
		var found, created bool
		var err error
		if s.store != nil {
			c, found, err = s.store.ClaimOfProject(ctx, s.project, token)
		}
		if err == nil && !found && create != nil {
			if rolePrompt != "" {
				path := rolePromptPath(s.stateDir, token)
				if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
					err = os.WriteFile(path, []byte(rolePrompt), 0o600)
				}
				if err != nil {
					err = fmt.Errorf("keep the role prompt of %s: %w", token, err)
				}
			}
			if err == nil {
				c, err = s.deps.Store.AdmitClaim(ctx, *create)
				found, created = err == nil, err == nil
			}
		}
		var machine *supervise.Machine
		if err == nil && found {
			machine, err = supervise.NewMachine(s.ctx, s.deps, c)
		}
		s.mu.Lock()
		delete(s.loading, token)
		if s.stopped && err == nil {
			err = errors.New("the daemon is stopping")
		}
		var release func()
		if err == nil && found {
			s.add(token, machine)
			held, _ := s.supervisedMember(token)
			release = s.pinLocked(token, held)
			if s.overMoves != moves {
				held.inbox.put(supervise.OverMoved{Claim: token})
			}
		}
		close(ready)
		s.mu.Unlock()
		return machine, release, found && err == nil, created && err == nil, err
	}
}

func (s *supervisor) pinLocked(token claim.Token, held *member) func() {
	held.pins++
	var once sync.Once
	return func() {
		once.Do(func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if current, ok := s.supervisedMember(token); ok && current == held {
				held.pins--
				if held.pins == 0 {
					s.evictLocked(token, held)
				}
			}
		})
	}
}

func (s *supervisor) evict(machine *supervise.Machine) {
	token := machine.View().Token
	s.mu.Lock()
	defer s.mu.Unlock()
	if held, ok := s.supervisedMember(token); ok && held.machine == machine {
		s.evictLocked(token, held)
	}
}

func (s *supervisor) evictLocked(token claim.Token, held *member) {
	if s.keepOverMachines || held.pins != 0 || !held.machine.Evict() {
		return
	}
	s.members.Delete(token)
	if old := s.all.Load(); old != nil {
		next := make([]*supervise.Machine, 0, len(*old)-1)
		for _, machine := range *old {
			if machine != held.machine {
				next = append(next, machine)
			}
		}
		s.all.Store(&next)
	}
	held.inbox.close()
}

// overMoved is the records' word, once a write of issue's standing committed, that the write moved
// the issue into or out of the statuses that take it out of the workflow for good, and with them
// the over mark of each queued claim of it (record.StandingWrite.OverMoved; the store's
// issues_status_moves_claims_over): left is whether it left. It runs takeOverMove on a goroutine
// of its own once the boot has restored its claims (restored), so a move the boot's listing
// applies reaches the machines the restore built, and the writer's commit waits on no read.
func (s *supervisor) overMoved(issue string, left bool) {
	go func() {
		select {
		case <-s.restored:
		case <-s.ctx.Done():
			return
		}
		s.takeOverMove(pg.Worker(s.ctx, pg.ClassSupervise), issue, left)
	}()
}

// takeOverMove has the machines of issue take the over mark its move left on each claim's row.
//
// Where the issue left, each machine of it the supervisor holds is posted supervise.OverMoved: it
// rereads its row's mark, and one that is over leaves the supervisor once it is idle (evict). The
// issue's machines are found by the claim each publishes (Published), which takes no machine's lock
// and copies nothing, over every member: a move of an issue into or out of the workflow is rare
// beside the claims held.
//
// Where the issue came back, no claim of it is over, and each gets its machine as the boot builds
// one for every live claim (superviseLiveClaimsOf).
//
// Either way the move is counted (overMoves) before any machine is told, so a load whose read may
// have come before the move, and whose machine the supervisor did not hold to tell, has its
// machine reread the mark as it adds it (acquire).
func (s *supervisor) takeOverMove(ctx context.Context, issue string, left bool) {
	s.mu.Lock()
	s.overMoves++
	s.mu.Unlock()
	if !left {
		s.superviseLiveClaimsOf(ctx, issue)
		return
	}
	s.everyMember(func(token claim.Token, held *member) bool {
		if held.machine.Published().Issue == issue {
			s.post(token, supervise.OverMoved{Claim: token})
		}
		return true
	})
}

// superviseLiveClaimsOf pins the machine of each live claim of issue (not over; MachineOf), which
// builds the machine of one the supervisor holds none of, evicted or never built while the claim was
// over, as the boot would build it; has that machine decide supervise.OverMoved, so it takes the
// mark its row holds; and only then releases the pin.
//
// A machine the supervisor still holds from while its claim was over, kept by a request's pin or a
// decision under way, holds that stale mark until it decides the reread. Posted, the reread would
// wait in the machine's queue, and the release of the request's last pin, or the end of the
// decision, would evict the machine first and close the queue with the reread in it, leaving the
// live claim with no machine. The pin this holds through the decision keeps the machine supervised
// until its mark is the row's, after which it is no longer over and stays.
//
// A failed read or build is logged, and that claim's machine is built on demand, as an over
// claim's is. A failed reread is logged too, and leaves the machine's claim not over
// (supervise.OverMoved), so the machine stays.
func (s *supervisor) superviseLiveClaimsOf(ctx context.Context, issue string) {
	claims, err := s.store.IssueClaims(ctx, s.project, issue)
	if err != nil {
		s.log.Warn("supervise: the claims of an issue that came back into the workflow could not be read; each is supervised on demand",
			"issue", issue, "error", err)
		return
	}
	for _, c := range claims {
		if c.Over {
			continue
		}
		machine, release, found, err := s.MachineOf(ctx, c.Token)
		if err != nil {
			s.log.Warn("supervise: a live claim of an issue that came back into the workflow could not be supervised; it is supervised on demand",
				"claim", c.Token, "issue", issue, "error", err)
			continue
		}
		if !found {
			continue
		}
		if err := machine.Handle(ctx, supervise.OverMoved{Claim: c.Token}); err != nil {
			s.log.Warn("supervise: a live claim of an issue that came back into the workflow could not reread its over mark; its machine stays, its claim taken as not over",
				"claim", c.Token, "issue", issue, "error", err)
		}
		release()
	}
}

// ShownClaims is the set shown by the operator's unfiltered list.
func (s *supervisor) ShownClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.ShownClaims(ctx, s.project, s.dispatchProject, time.Now().UTC())
}

// LiveClaims is every claim of this daemon's project that is not over (store.LiveClaims).
func (s *supervisor) LiveClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.LiveClaims(ctx, s.project)
}

// IssueClaims is every claim of issue under this daemon's project, in any state
// (store.IssueClaims).
func (s *supervisor) IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error) {
	return s.store.IssueClaims(ctx, s.project, issue)
}

// TreeLiveClaims is every claim of tree under this daemon's project that is not over
// (store.TreeLiveClaims).
func (s *supervisor) TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error) {
	return s.store.TreeLiveClaims(ctx, s.project, tree)
}

// ClaimOfProject is the claim of token where this daemon's project holds it
// (store.ClaimOfProject).
func (s *supervisor) ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProject(ctx, s.project, token)
}

// GrantClaim is the claim of issue under this daemon's project that stands in tree and holds
// session (store.GrantClaim).
func (s *supervisor) GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error) {
	return s.store.GrantClaim(ctx, s.project, issue, tree, session)
}

// ShownClaimsPage is one page of the claims shown by the operator's list.
func (s *supervisor) ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	return s.store.ShownClaimsPage(ctx, s.project, s.dispatchProject, time.Now().UTC(), after, limit)
}

// ReadClaim is the claim of token in any state, and false where no claim holds it
// (store.ReadClaim).
func (s *supervisor) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ReadClaim(ctx, token)
}

// Step is one claim's step record as the store holds it, for the operator routes that answer one
// claim (api.Supervisor): no machine carries it, since the daemon writes every step through a
// narrow call of its own (supervise's putStep).
func (s *supervisor) Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	return s.store.ClaimStep(ctx, token)
}

// restore builds the machine of every claim the store held at boot, and reports the claims whose
// launch the last daemon began and never finished: live with no locator — launching, its process,
// if one opened at all, never recorded, or in any later live state a daemon wrote with no process
// recorded (supervise.Claim.UnfinishedLaunch). Each is restored launching, a starting state: the
// daemon cannot yet say whether a process runs for it, and the boot's pass over unfinished launches
// (launchUnfinished) reads the runtime for it and either records it running or relaunches it.
// Every boot claim is normalized before the store and NewMachine see it, so
// state a claim holds only with a recorded process cannot survive a repair. Each repair is logged
// with the state it was stored in, and written back into claims, so the boot's later passes over
// them (refreshStalePlugins, replayTerminal) read it as restored rather than as a live claim with
// no process.
//
// Each write of a repaired claim runs on a bound of its own (claimCall), made just before it and
// cancelled as soon as it returns, so no one budget covers the loop; ctx, which a stop of the
// daemon ends, is read at the head of each claim, so a stop ends the loop between two claims.
func (s *supervisor) restore(ctx context.Context, claims []supervise.Claim) ([]claim.Token, error) {
	var unfinished []claim.Token
	for i, c := range claims {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Before the repair below moves a ready, working or idle claim back to launching: the
		// start failure goes by the state the claim's agent last reached.
		dropped := supervise.DropStaleStartFailure(&c)
		unfinishedLaunch := c.UnfinishedLaunch()
		repaired := unfinishedLaunch && c.State != supervise.StateLaunching
		if repaired {
			s.log.Warn("supervise: restoring a launch the previous daemon did not finish as launching; no process is recorded for it",
				"claim", c.Token, "stored", c.State, "generation", c.Generation)
			c.State = supervise.StateLaunching
		}
		enrollment, normalized := supervise.NormalizeClaim(&c)
		normalized = normalized || repaired || dropped
		if normalized {
			writing, endWriting := s.claimCall(ctx, restoreWriteCall(c.Token))
			over, err := s.deps.Store.PutClaim(writing, supervise.StoredClaim(c))
			endWriting()
			if err != nil {
				return nil, err
			}
			// The machine is built over the mark the repair's write left, as every claim write's
			// answer leaves it (supervise.Store).
			c.Over = over
			claims[i] = c
		}
		if enrollment != nil {
			go supervise.RevokeEnrollment(s.ctx, s.deps, s.log.With("claim", string(c.Token)), *enrollment)
		}
		// A claim the boot before released and never relaunched (supervise.Claim.OwedBootRelaunch)
		// is the boot's to relaunch too: its release answers released with nothing written.
		if unfinishedLaunch || c.OwedBootRelaunch() {
			unfinished = append(unfinished, c.Token)
		}
		m, err := supervise.NewMachine(s.ctx, s.deps, c)
		if err != nil {
			return nil, err
		}
		s.mu.Lock()
		s.add(c.Token, m)
		s.mu.Unlock()
	}
	return unfinished, nil
}

// add supervises m, starting the goroutine that feeds it. The caller holds mu.
func (s *supervisor) add(token claim.Token, m *supervise.Machine) {
	m.OnDurableState(s.durableState)
	m.OnQuiescent(s.evict)
	queue := newInbox()
	held := &member{token: token, machine: m, inbox: queue}
	s.members.Store(token, held)
	var all []*supervise.Machine
	if held := s.all.Load(); held != nil {
		all = *held
	}
	all = append(all, m)
	s.all.Store(&all)
	s.feeding.Add(1)
	// One claim's events are handled one at a time on this goroutine, beside every other
	// machine's, and each decision writes the claim through the store, so the machine works under
	// a hold mark of its own (pg.Worker): on the supervisor's one context the
	// first machine inside a transaction would have the pool refuse every other machine its first
	// connection.
	working := pg.Worker(s.ctx, pg.ClassSupervise)
	go func() {
		defer s.feeding.Done()
		for {
			item, ok := queue.take()
			if !ok {
				return
			}
			if item.drained != nil {
				// Every event posted before the mark is handled: its asker may go on.
				close(item.drained)
				continue
			}
			ev := item.ev
			if s.beforeDecision != nil {
				s.beforeDecision(token, ev)
			}
			if err := m.Handle(working, ev); err != nil {
				s.decisionFailed(token, fmt.Sprintf("%T", ev), err, "supervise: an event failed")
			}
		}
	}()
}

// decisionFailed logs err, a decision on token's claim failing (what names it: the event its
// machine handled, or the release of an uncertain launch), as failed says: at Error, unless the
// daemon's stop ended it, which is no fault, since the next boot takes the claim up, or unless it
// answers only that the launch it ran was of a start whose work its issue left
// (supervise.StartLeftAlone), which left the claim queued with no process started and is no fault
// either: the machine wrote its own line (the boot's relaunch of a launch the previous daemon left,
// a project's resume letting out a launch its pause held), or unless an operator's or the
// controller's stop cut its launch short (supervise.ErrStartStopped), a request a person made. It
// reports whether the failure is a fault.
func (s *supervisor) decisionFailed(token claim.Token, what string, err error, failed string) bool {
	if s.ctx.Err() != nil {
		s.log.Info("supervise: the daemon's stop ended a decision; the next boot takes the claim up",
			"claim", token, "event", what, "error", err)
		return false
	}
	if supervise.StartLeftAlone(err) {
		s.log.Info("supervise: the launch this decision ran was of a start whose work its issue has left; it started no process",
			"claim", token, "event", what, "error", err)
		return false
	}
	if errors.Is(err, supervise.ErrStartStopped) {
		s.log.Info("supervise: an operator's or the controller's stop cut the launch this decision ran short; it started no process",
			"claim", token, "event", what, "error", err)
		return false
	}
	s.log.Error(failed, "claim", token, "event", what, "error", err)
	return true
}

// inDecision is every claim whose machine is deciding an event now, whoever handed it the event,
// as "<claim> (<event type>)", in claim order. It waits on no decision and no lock a decision holds.
func (s *supervisor) inDecision() []string {
	busy := []string{}
	for _, m := range s.supervised() {
		if ev := m.Deciding(); ev != nil {
			busy = append(busy, fmt.Sprintf("%s (%T)", m.View().Token, ev))
		}
	}
	slices.Sort(busy)
	return busy
}

// post queues ev for the claim's machine and answers whether it delivered. An event for a claim
// the daemon does not supervise, or one that arrives once supervision is stopping, goes nowhere
// and answers false.
func (s *supervisor) post(token claim.Token, ev supervise.Event) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stopped {
		return false
	}
	m, ok := s.supervisedMember(token)
	if !ok {
		s.log.Warn("supervise: an event for a claim this daemon does not supervise", "claim", token,
			"event", fmt.Sprintf("%T", ev))
		return false
	}
	m.inbox.put(ev)
	return true
}

// drained puts the stream's mark (stream.Drained) in token's inbox behind every event posted to it
// before, and the machine's feeder closes done once it has handled them (add). A claim the daemon
// does not supervise, or supervision that is stopping, has nothing left to handle: done is closed
// at once.
func (s *supervisor) drained(token claim.Token, done chan<- struct{}) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	m, ok := s.supervisedMember(token)
	if s.stopped || !ok {
		close(done)
		return
	}
	m.inbox.mark(done)
}

// pump hands each worker-stream event to its claim's machine, in the order the stream queued them,
// until the stream ends. A mark an agent's request queued (stream.Drained) goes behind the events
// posted before it (supervisor.drained). A mark a fact's read asked for (stream.Passed) is closed
// once the pump has taken every event before it. A launch's last model totals
// (stream.FinalTotals) are kept in the store (keepFinal). Every other event is the machine's own
// (superviseEvent).
func (s *supervision) pump() {
	for ev := range s.stream.Events() {
		if mark, ok := ev.(stream.Drained); ok {
			s.supervisor.drained(mark.Claim, mark.Done)
			continue
		}
		if mark, ok := ev.(stream.Passed); ok {
			close(mark.Done)
			continue
		}
		if final, ok := ev.(stream.FinalTotals); ok {
			// No machine decides on what a launch counted. So the pump takes the totals itself.
			s.keepFinal(final)
			continue
		}
		mapped, err := superviseEvent(ev)
		if err != nil {
			s.log.Error("worker stream: an event no machine can take", "error", err)
			continue
		}
		s.supervisor.post(claimOf(mapped), mapped)
	}
}

// keepFinalBound bounds the write of one launch's final totals (keepFinal), and on its own the
// count of the steps whose end awaited them (countLateFinal).
const keepFinalBound = 30 * time.Second

// keepFinal keeps final, what a launch's shim counted as its harness exited, as the final totals
// of that launch (record.Store.KeepFinal). A step that the launch ended during reads them in the
// place of a read at its end. The write runs on a goroutine of its own, so the pump waits on no
// store. It is bounded by keepFinalBound, and a failure is logged. A step that needed the totals
// then says that it does not know its counts.
//
// The pump enters the write in supervisor.finals before it takes the stream's next event, and the
// write leaves it when it ends. A fact's read of its agents' totals waits for such a write in
// three cases, within the fact's one bound (workflowRuntime.readTotals): a write already under way
// when the read starts; the write of a launch whose read the shim refused because its harness
// exited, whose frame the shim sends right after the refusal; and a write the stream read from a
// connection that was gone or closed under the read, once the pump has taken every event that
// connection sent (stream.Listener.Pass). The write takes no machine, so a machine that waits for
// it in its own decision waits on the store alone. Where the step end keeps a late count, a later
// count pass uses the stored final totals once they commit; a daemon restart also recovers them.
//
// The frame can come before the claim write that records the launch's process, which adds the
// launch's row with its profile: the shim says hello once its try's boot token is written, before
// the runtime answers the start, and a harness can exit at once, or that write can fail. The row
// this write then adds takes the profile the claim's machine built that launch on
// (supervise.Machine.LaunchProfileAt), read as the frame arrives, and the claim write's insert
// leaves the row as it stands. A launch the machine did not build — one an earlier daemon started —
// gets a row with no profile, never one inferred from the current catalog. Its totals remain available and its
// unknown profile never replaces the recorded transcript's own profile (supervise.Claim.SessionRun).
func (s *supervision) keepFinal(final stream.FinalTotals) {
	key := record.LaunchKey{Claim: final.Claim, Generation: final.Generation}
	read := record.LaunchRead{Totals: final.Totals, At: s.plan.totalsClock.Now()}
	profile := ""
	if m, ok := s.supervisor.supervisedMachine(final.Claim); ok {
		profile = m.LaunchProfileAt(final.Generation)
	}
	done := s.supervisor.finals.begin(key)
	go func() {
		if s.writeFinal(final, key, read, profile, done) {
			s.countLateFinal(key)
		}
	}()
}

// writeFinal keeps read, final's totals, as the final totals of the launch key, with profile, in
// a transaction of its own bounded by keepFinalBound, and then ends the write in supervisor.finals
// with done. It answers whether the write committed, and logs a write that did not.
func (s *supervision) writeFinal(final stream.FinalTotals, key record.LaunchKey, read record.LaunchRead, profile string, done func()) bool {
	defer done()
	if s.plan.beforeKeepFinal != nil {
		s.plan.beforeKeepFinal(final)
	}
	ctx, cancel := context.WithTimeout(pg.Worker(s.supervisor.ctx, pg.ClassSupervise), keepFinalBound)
	defer cancel()
	if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().KeepFinal(ctx, tx, key, read, profile)
	}); err != nil {
		s.log.Warn("worker stream: a launch's final totals were not kept, so a step it ended in does not know its counts",
			"claim", string(final.Claim), "generation", final.Generation, "error", err)
		return false
	}
	return true
}

// countLateFinal settles pending counts after the launch key's final totals are kept
// (supervision.finalKept), in a transaction under the fact lock, bounded by keepFinalBound.
// If that transaction fails, a later count pass or boot retries from stored finals.
//
// It takes the pool's fact turn before it begins the transaction, as every fact does
// (store.Pool.FactTurn, intake.ApplyFact). The transaction holds the fact lock until it commits,
// so a connection taken before the turn would be held for the whole wait on the lock, and a burst
// of ended launches — a pod's roles released, a pause — would hold every connection of the pool
// behind one long fact, the cycle poolguard.ErrNestedAcquire and FactTurn describe, and each count
// would wait its bound (which feeds the end's own bound). The turn moves that wait out of the
// pool: at most one count waits on the lock holding a connection. The launch's final write is
// already kept before this runs (writeFinal in keepFinal), so a ctx that ends while it waits for
// the turn — the bound passed, or the daemon stopping — leaves the line holding nothing, and the
// count is retried the next time a final is kept or counted.
func (s *supervision) countLateFinal(key record.LaunchKey) {
	if s.finalKept == nil {
		return
	}
	ctx, cancel := context.WithTimeout(pg.Worker(s.supervisor.ctx, pg.ClassFacts), keepFinalBound)
	defer cancel()
	notCounted := func(err error) {
		s.log.Warn("worker stream: the pass triggered by a kept final over this project's late counts failed, so the steps awaiting final totals are not counted yet; a later kept final or the boot retries it",
			"trigger_claim", string(key.Claim), "trigger_generation", key.Generation, "error", err)
	}
	turn, err := s.supervisor.store.Pool().FactTurn(ctx)
	if err != nil {
		notCounted(err)
		return
	}
	defer turn()
	if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := intake.SerializeFacts(ctx, tx); err != nil {
			return err
		}
		return s.finalKept(ctx, tx)
	}); err != nil {
		notCounted(err)
	}
}

// pendingFinals is each write of a launch's final totals (supervision.keepFinal) under way, ended
// within finalsKept, or awaited by a fact before it began (expect), by launch.
type pendingFinals struct {
	mu     sync.Mutex
	writes map[record.LaunchKey]*finalWrite
}

// finalWrite is one launch's write of its final totals: done closes when it ends. begun says the
// stream handed the totals over, and at is when the entry was made, began or ended.
type finalWrite struct {
	done         chan struct{}
	begun, ended bool
	at           time.Time
}

// finalsKept is how long an ended write, or one a fact awaited that never began, stays entered: a
// read the shim refuses after its harness exited awaits a write that may have ended before it.
const finalsKept = 10 * time.Minute

// keptWrite is a write a fact waits for: its launch, and what its end closes.
type keptWrite struct {
	key  record.LaunchKey
	done <-chan struct{}
}

// begin enters key's write as under way, and answers the call that ends it. A write a fact
// awaited before it began (expect) is that write; a second frame of the same launch is a new one.
func (p *pendingFinals) begin(key record.LaunchKey) func() {
	p.mu.Lock()
	write := p.entryLocked(key)
	if write.begun {
		write = &finalWrite{done: make(chan struct{})}
		p.writes[key] = write
	}
	write.begun, write.at = true, time.Now()
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		write.ended, write.at = true, time.Now()
		p.mu.Unlock()
		close(write.done)
	}
}

// underWay is each write of the final totals of agents under way now.
func (p *pendingFinals) underWay(agents []claim.Token) []keptWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	var under []keptWrite
	for key, write := range p.writes {
		if write.begun && !write.ended && slices.Contains(agents, key.Claim) {
			under = append(under, keptWrite{key: key, done: write.done})
		}
	}
	return under
}

// expect is key's write, under way, ended within finalsKept, or not begun yet, in which case it is
// entered now and its end is the write that begins for key next.
func (p *pendingFinals) expect(key record.LaunchKey) keptWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return keptWrite{key: key, done: p.entryLocked(key).done}
}

// entryLocked is key's entry, made where there is none, after the entries ended or never begun
// more than finalsKept ago are dropped. The caller holds mu.
func (p *pendingFinals) entryLocked(key record.LaunchKey) *finalWrite {
	now := time.Now()
	if p.writes == nil {
		p.writes = map[record.LaunchKey]*finalWrite{}
	}
	for at, write := range p.writes {
		if (write.ended || !write.begun) && now.Sub(write.at) > finalsKept {
			delete(p.writes, at)
		}
	}
	write, ok := p.writes[key]
	if !ok {
		write = &finalWrite{done: make(chan struct{}), at: now}
		p.writes[key] = write
	}
	return write
}

// streamDrainBound bounds how long an agent's request waits for its claim's machine
// (supervision.awaitStream), and each fact's reads of its agents' totals and its waits for their
// final totals (readTotals).
const streamDrainBound = 5 * time.Second

// awaitStream is awaitStreamWithin at streamDrainBound: what an agent's own request — a
// completion, a sign-off, a move back — waits for before its fact applies (api.Options.AwaitStream).
func (s *supervision) awaitStream(ctx context.Context, token claim.Token) {
	s.awaitStreamWithin(ctx, token, streamDrainBound)
}

// awaitStreamWithin waits until token's machine has handled every worker-stream event the stream
// had queued when it was called (stream.Listener.Drain), or until bound or ctx ends first. The
// agent's frames and its HTTP request reach the daemon apart, and the request is applied at once
// while its frames wait behind the claim's machine, so a completion would end its step reading
// the model of an answer older than the one the stream already read (workflow's endStep,
// supervise's LastAnswer). A frame the stream has not queued yet is not waited for. A wait that
// runs out its bound says so in one line naming the claim and how long it waited, and the request
// goes on.
func (s *supervision) awaitStreamWithin(ctx context.Context, token claim.Token, bound time.Duration) {
	started := time.Now()
	done := s.stream.Drain(token)
	if s.plan.streamWaitBegan != nil {
		s.plan.streamWaitBegan(token)
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	select {
	case <-done:
	case <-ctx.Done():
	case <-timer.C:
		s.log.Warn("supervise: an agent's request waited out its bound for the claim's machine to handle what the stream read before it, and goes on",
			"claim", token, "waited", time.Since(started).Round(time.Millisecond))
	}
}

// count is how many claims the daemon supervises. It waits on no lock a decision holds.
func (s *supervisor) count() int {
	return len(s.supervised())
}

// supervised is every machine the daemon supervises, read without mu (all), clipped to its length
// so that a caller's append copies rather than writing into the capacity add appends to.
func (s *supervisor) supervised() []*supervise.Machine {
	if held := s.all.Load(); held != nil {
		return slices.Clip(*held)
	}
	return nil
}

// supervisedMachine reads the current member without taking the supervisor lock.
// A concurrent eviction can remove that member immediately after this read.
func (s *supervisor) supervisedMachine(token claim.Token) (*supervise.Machine, bool) {
	m, ok := s.supervisedMember(token)
	if !ok {
		return nil, false
	}
	return m.machine, true
}

// halt feeds no machine another event, and waits for nothing.
func (s *supervisor) halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for _, m := range s.everyMember {
		m.inbox.close()
	}
}

// stop feeds no machine another event and waits for every event being handled to finish.
func (s *supervisor) stop() {
	s.halt()
	s.feeding.Wait()
}

// wait blocks until every send any machine started has had its outcome handled.
func (s *supervisor) wait() {
	for _, m := range s.supervised() {
		m.Wait()
	}
}

// helloResolver maps a shim's hello to the launch its boot token was minted for, once every stored
// claim is supervised. A token of a claim this daemon does not supervise — another project's row
// in a shared database — is unknown: its connection would have no machine to report to. The token
// is resolved first, bounded by timeout: the worker-stream port is plaintext and
// reachable from any pod, Hello2 requires only a non-empty string, and holding an unresolved
// connection with no deadline would let any client pin a goroutine and a file descriptor for the
// whole boot wait by sending a garbage token, with no cap on how many could. Only a token
// ClaimByBootTokenHash proves real — a durable Postgres fact independent of supervision — goes on
// to wait for restoration: a live pane reconnecting while the boot's readiness gate still waits
// out an unreachable NATS or Dispatch (daemon.go's run, LEGION-580) is held, not rejected, on
// s.ctx alone with no deadline of its own, since the shim it answers waits for hello_ack the same
// way and supervision.stop cancels s.ctx before the stream closes, releasing every held hello
// rather than leaving one to time out mid-boot naming a credential problem that does not exist.
// The token is resolved again once restoration ends, under a fresh bound: the hold lasts as long
// as the boot's readiness gate waits and its terminal replay runs (supervision.start), and the
// first resolve's generation and Stale flag are only ever as fresh as the moment they were read.
// Judging the hold by that first result would accept a generation its claim has left meanwhile,
// taking the stream slot the new generation's own hello then finds "already bound to a live
// stream".
//
// A store that fails either read answers the hello with that error, never as an unknown token: the
// failure says nothing about the token, and the listener closes the connection unrefused for the
// shim to redial (stream.HelloResolver).
func (s *supervisor) helloResolver(tokens *api.BootTokens, timeout time.Duration) stream.HelloResolver {
	resolve := func(bootToken string) (api.BootToken, bool, error) {
		// Every hello is resolved on its own connection's goroutine, beside every other, so each
		// read takes a hold mark of its own (pg.Worker).
		ctx, cancel := context.WithTimeout(pg.Worker(s.ctx, pg.ClassSupervise), timeout)
		defer cancel()
		return tokens.Resolve(ctx, bootToken)
	}
	return func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if _, known, err := resolve(bootToken); err != nil || !known {
			return "", 0, false, false, err
		}
		select {
		case <-s.restored:
		case <-s.ctx.Done():
			s.log.Info("worker stream: a hello's boot token was real, but the boot never became ready", "error", s.ctx.Err())
			return "", 0, false, false, nil
		}
		launch, known, err := resolve(bootToken)
		if err != nil || !known {
			return "", 0, false, false, err
		}
		if _, supervised := s.Machine(launch.Claim); !supervised {
			return "", 0, false, false, nil
		}
		// Under a pane user, a shim of a pane an earlier daemon left waits until the runtime has
		// read that its agent runs as that user, or replaced it (runtime.PaneUserHelloChecker):
		// the error closes the connection unacked, and the shim redials.
		if checker, ok := s.deps.Runtime.(runtime.PaneUserHelloChecker); ok {
			if err := checker.CheckPaneUserHello(launch.Claim); err != nil {
				return "", 0, false, false, err
			}
		}
		return launch.Claim, launch.Generation, launch.Stale, true, nil
	}
}

// superviseEvent is the machine's event for a worker stream event: every agent fact the stream
// reports has one.
func superviseEvent(ev stream.Event) (supervise.Event, error) {
	switch ev := ev.(type) {
	case stream.Hello:
		hello := supervise.StreamHello{Claim: ev.Claim, Generation: ev.Generation}
		if ev.AgentSecrets != nil {
			hello.AgentSecrets = &supervise.AgentSecretsIdentity{Thumbprint: ev.AgentSecrets.Thumbprint, PodToken: ev.AgentSecrets.PodToken}
		}
		return hello, nil
	case stream.TurnStart:
		return supervise.StreamTurnStart{Claim: ev.Claim, DeliveryID: ev.DeliveryID}, nil
	case stream.TurnEnd:
		return supervise.StreamTurnEnd{Claim: ev.Claim}, nil
	case stream.ToolStep:
		return supervise.StreamToolStep{Claim: ev.Claim, Tool: ev.Tool, CallID: ev.CallID,
			ArgsBytes: ev.ArgsBytes, ArgsHash: ev.ArgsHash, End: ev.End, ConnSequence: ev.ConnSequence}, nil
	case stream.PromptResult:
		return supervise.StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID,
			AgentInvoked: ev.AgentInvoked, Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable,
			HTTPStatus: ev.HTTPStatus, Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome,
			TurnSequence: ev.TurnSequence, Generation: ev.Generation}, nil
	case stream.LateRefusal:
		return supervise.StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, Error: ev.Error, Outcome: ev.Outcome,
			Replayed: ev.Replayed, Unanswered: ev.Unanswered, ConnSequence: ev.ConnSequence, Request: ev.Request}, nil
	case stream.Answered:
		return supervise.StreamAnswered{Claim: ev.Claim, Model: shimwire.ModelName(ev.Provider, ev.Model), Generation: ev.Generation}, nil
	case stream.Closed:
		return supervise.StreamClosed{Claim: ev.Claim}, nil
	}
	return nil, fmt.Errorf("worker stream: no supervise event for a %T", ev)
}

// claimOf is the claim a stream event's supervise event is for.
func claimOf(ev supervise.Event) claim.Token {
	switch ev := ev.(type) {
	case supervise.StreamHello:
		return ev.Claim
	case supervise.StreamTurnStart:
		return ev.Claim
	case supervise.StreamTurnEnd:
		return ev.Claim
	case supervise.StreamToolStep:
		return ev.Claim
	case supervise.StreamPromptResult:
		return ev.Claim
	case supervise.StreamLateRefusal:
		return ev.Claim
	case supervise.StreamAnswered:
		return ev.Claim
	case supervise.StreamClosed:
		return ev.Claim
	}
	return ""
}

// knownClaims is what the orphan sweep is told of: every claim of claims whose token is not unread,
// with its process when one runs. A queued or failed claim is known with no locator, so a runtime
// that deletes what belongs to no known claim leaves what such a claim still holds. unread is the
// tokens of the sweep list's machine-only entries (sweepClaims), which the live read did not hold:
// an over claim's, whose resources go, or a claim's made after the read, which the next sweep knows.
func knownClaims(claims []supervise.Claim, unread map[claim.Token]bool) []runtime.Known {
	known := make([]runtime.Known, 0, max(0, len(claims)-len(unread)))
	for _, c := range claims {
		if !unread[c.Token] {
			known = append(known, runtime.Known{Claim: c.Token, Locator: c.Locator})
		}
	}
	return known
}

// inbox is one machine's queue of events: unbounded, so neither pump ever waits on a machine that
// is deciding — the worker stream's own queue is unbounded for the same reason — and in order,
// so a claim sees its events as its sources reported them. It also holds the stream's marks
// (drained), in the same order.
type inbox struct {
	mu     sync.Mutex
	items  []inboxItem
	closed bool
	wake   chan struct{}
}

// inboxItem is an event for the machine, or a mark whose drained channel the machine's feeder
// closes once it has handled every event before it.
type inboxItem struct {
	ev      supervise.Event
	drained chan<- struct{}
}

func newInbox() *inbox { return &inbox{wake: make(chan struct{}, 1)} }

func (b *inbox) put(ev supervise.Event) {
	b.mu.Lock()
	b.items = append(b.items, inboxItem{ev: ev})
	b.mu.Unlock()
	b.signal()
}

// mark puts done behind every event put before it. Its one caller (supervisor.drained) holds the
// supervisor's read lock and has seen supervision not stopped, and only halt closes an inbox, under
// the write lock after it sets stopped, so the inbox is open here; close closes a mark it holds.
func (b *inbox) mark(done chan<- struct{}) {
	b.mu.Lock()
	b.items = append(b.items, inboxItem{drained: done})
	b.mu.Unlock()
	b.signal()
}

func (b *inbox) signal() {
	select {
	case b.wake <- struct{}{}:
	default:
	}
}

// take is the next item, waiting for one; false once the inbox is closed, whatever it still
// holds.
func (b *inbox) take() (inboxItem, bool) {
	for {
		b.mu.Lock()
		if b.closed {
			b.mu.Unlock()
			return inboxItem{}, false
		}
		if len(b.items) > 0 {
			item := b.items[0]
			b.items = b.items[1:]
			b.mu.Unlock()
			return item, true
		}
		b.mu.Unlock()
		<-b.wake
	}
}

// close ends the inbox. A mark it still holds is closed, since no event before it will be
// handled now and its asker waits for nothing more. A refresh post it still holds gives back the
// credit of the stale-plugin refresh gate it carries, since no machine will decide that post and
// the post is the credit's one holder until one does (supervise.RefreshGate, its rule of return).
func (b *inbox) close() {
	b.mu.Lock()
	b.closed = true
	for _, item := range b.items {
		if item.drained != nil {
			close(item.drained)
		}
		if stale, ok := item.ev.(supervise.StalePlugin); ok {
			stale.Credit.Release()
		}
	}
	b.items = nil
	b.mu.Unlock()
	b.signal()
}
