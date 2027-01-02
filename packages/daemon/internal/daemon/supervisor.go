package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var _ api.Supervisor = (*supervisor)(nil)

type supervisor struct {
	ctx             context.Context
	deps            supervise.Deps
	reviewHolds     *reviewRolePods
	store           *store.Store
	project         string
	dispatchProject string
	stateDir        string
	log             *slog.Logger
	restored        chan struct{}
	durableState    func(supervise.Claim, supervise.ClaimState)
	beforeDecision  func(claim.Token, supervise.Event)
	claimCall       func(ctx context.Context, call string) (context.Context, context.CancelFunc)
	finals          pendingFinals
	streamPassed    func() <-chan struct{}
	pumping         atomic.Bool

	mu               sync.RWMutex
	stopped          bool
	keepOverMachines bool
	feeding          sync.WaitGroup
	members          sync.Map
	all              atomic.Pointer[[]*supervise.Machine]
	loading          map[claim.Token]chan struct{}
	overMoves        uint64
	// podRounds wakes the orphan sweep's pod update walk before its next tick (wantPodRound).
	podRounds chan struct{}
}

type member struct {
	token   claim.Token
	machine *supervise.Machine
	inbox   *inbox
	pins    int
}

func newSupervisor(ctx context.Context, st *store.Store, project, dispatchProject, stateDir string, log *slog.Logger) *supervisor {
	return &supervisor{
		ctx: ctx, store: st, project: project, dispatchProject: dispatchProject, stateDir: stateDir, log: log,
		restored:  make(chan struct{}),
		claimCall: plan{}.claimCall,
		podRounds: make(chan struct{}, 1),
	}
}

// wantPodRound asks the orphan sweep to walk the pod updates now: a start waits for its pod's round, a round
// opened, or a worker answered one. One wake stands for any number of asks, and an ask never waits.
func (s *supervisor) wantPodRound(string) {
	select {
	case s.podRounds <- struct{}{}:
	default:
	}
}

func (s *supervisor) supervisedMember(token claim.Token) (*member, bool) {
	held, ok := s.members.Load(token)
	if !ok {
		return nil, false
	}
	return held.(*member), true
}

func (s *supervisor) everyMember(yield func(claim.Token, *member) bool) {
	s.members.Range(func(token, held any) bool {
		return yield(token.(claim.Token), held.(*member))
	})
}

func (s *supervisor) Machine(token claim.Token) (*supervise.Machine, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.supervisedMachine(token)
}

// KeyHolders are the claims whose present process holds the key with this thumbprint.
func (s *supervisor) KeyHolders(thumbprint string) []claim.Token {
	s.mu.RLock()
	defer s.mu.RUnlock()
	var holders []claim.Token
	for token := range s.everyMember {
		if m, ok := s.supervisedMachine(token); ok && thumbprint != "" && m.ProcessKey() == thumbprint {
			holders = append(holders, token)
		}
	}
	return holders
}

func (s *supervisor) sendHeldTasks() {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stopped {
		return
	}
	for token, member := range s.everyMember {
		member.inbox.put(supervise.ProjectReleaseCleared{Claim: token})
	}
}

func (s *supervisor) OnDurableState(callback func(supervise.Claim, supervise.ClaimState)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.durableState = callback
	for _, member := range s.everyMember {
		member.machine.OnDurableState(callback)
	}
}

func (s *supervisor) Create(ctx context.Context, c supervise.Claim) (*supervise.Machine, func(), bool, error) {
	m, release, _, created, err := s.acquire(ctx, c.Token, &c)
	return m, release, created, err
}

func (s *supervisor) MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error) {
	m, release, found, _, err := s.acquire(ctx, token, nil)
	return m, release, found, err
}

func (s *supervisor) acquire(ctx context.Context, token claim.Token, create *supervise.Claim) (*supervise.Machine, func(), bool, bool, error) {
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
			c, err = s.deps.Store.AdmitClaim(ctx, *create)
			found, created = err == nil, err == nil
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

func (s *supervisor) ShownClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.ShownClaims(ctx, s.project, s.dispatchProject, time.Now().UTC())
}

func (s *supervisor) LiveClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.LiveClaims(ctx, s.project)
}

func (s *supervisor) IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error) {
	return s.store.IssueClaims(ctx, s.project, issue)
}

func (s *supervisor) TreeLiveClaims(ctx context.Context, tree string) ([]supervise.Claim, error) {
	return s.store.TreeLiveClaims(ctx, s.project, tree)
}

func (s *supervisor) ClaimOfProject(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ClaimOfProject(ctx, s.project, token)
}

func (s *supervisor) GrantClaim(ctx context.Context, issue, tree, session string) (supervise.Claim, bool, error) {
	return s.store.GrantClaim(ctx, s.project, issue, tree, session)
}

func (s *supervisor) ShownClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	return s.store.ShownClaimsPage(ctx, s.project, s.dispatchProject, time.Now().UTC(), after, limit)
}

func (s *supervisor) Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	return s.store.ClaimStep(ctx, token)
}

func (s *supervisor) restore(ctx context.Context, claims []supervise.Claim) ([]claim.Token, error) {
	var unfinished []claim.Token
	for i, c := range claims {
		retried := false
	reload:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The boot snapshot can predate both the intent and its attachment.
		if retried || c.PendingEnrollment != nil || c.Locator != nil && s.deps.EnrollmentReceipt != nil {
			settled, found, err := supervise.ReadAfterSocketWrite(ctx, &s.deps, c)
			if err != nil {
				return nil, err
			}
			if !found {
				return nil, runtime.ErrHarnessUnconfirmed
			}
			c, claims[i] = settled, settled
		}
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
			if !retried && errors.Is(err, runtime.ErrHarnessRetirementChanged) {
				retried = true
				goto reload
			}
			if err != nil {
				return nil, err
			}
			c.Over = over
			claims[i] = c
		}
		if enrollment != nil {
			go supervise.RevokeEnrollment(s.ctx, s.deps, s.log.With("claim", string(c.Token)), *enrollment)
		}
		if unfinishedLaunch || c.BootRelaunchOwed || c.State == supervise.StateQueued && c.ArchitectExitStep != "" {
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
	working := pg.Worker(s.ctx, pg.ClassSupervise)
	go func() {
		defer s.feeding.Done()
		for {
			item, ok := queue.take()
			if !ok {
				return
			}
			if item.drained != nil {
				close(item.drained)
				continue
			}
			ev := item.ev
			if s.beforeDecision != nil {
				s.beforeDecision(token, ev)
			}
			if err := m.Handle(working, ev); err != nil {
				retry := s.decisionFailed(token, fmt.Sprintf("%T", ev), err, "supervise: an event failed")
				if spawn, ok := ev.(supervise.RequestSpawn); retry && ok && spawn.Unfinished && spawn.UnfinishedGeneration != nil &&
					errors.Is(err, supervise.ErrRetryOwedRelaunch) {
					s.deps.Clock.AfterFunc(s.deps.Timeouts.Probe, func() { s.post(token, spawn) })
				}
			}
		}
	}()
}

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
	s.log.Log(s.ctx, supervise.DecisionErrorLevel(err), failed, "claim", token, "event", what, "error", err)
	return true
}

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

const keepFinalBound = 30 * time.Second

func (s *supervision) keepFinal(final stream.FinalTotals) {
	key := record.LaunchKey{Claim: final.Claim, Generation: final.Generation}
	read := record.LaunchRead{Totals: final.Totals, At: final.ObservedAt, StableSince: final.StableSince}
	profile := ""
	if m, ok := s.supervisor.supervisedMachine(final.Claim); ok {
		profile = m.LaunchProfileAt(final.Generation)
	}
	done := s.supervisor.finals.begin(key, read)
	go func() {
		if s.writeFinal(final, key, read, profile, done) {
			s.countLateFinal(key)
		}
	}()
}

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

func (s *supervision) countLateFinal(key record.LaunchKey) {
	if s.finalKept == nil {
		return
	}
	ctx, cancel := context.WithTimeout(pg.Worker(s.supervisor.ctx, pg.ClassFacts), keepFinalBound)
	defer cancel()
	if err := store.TransactScoped(ctx, s.supervisor.store.Pool(), "count a late final", treelock.Exclusive(), s.finalKept); err != nil {
		s.log.Warn("worker stream: the pass triggered by a kept final over this project's late counts failed, so the steps awaiting final totals are not counted yet; a later kept final or the boot retries it",
			"trigger_claim", string(key.Claim), "trigger_generation", key.Generation, "error", err)
	}
}

type pendingFinals struct {
	mu     sync.Mutex
	writes map[record.LaunchKey]*finalWrite
}

type finalWrite struct {
	done         chan struct{}
	begun, ended bool
	at           time.Time
	observation  record.LaunchRead
}

const finalsKept = 10 * time.Minute

type keptWrite struct {
	key  record.LaunchKey
	done <-chan struct{}
}

func (p *pendingFinals) begin(key record.LaunchKey, read record.LaunchRead) func() {
	p.mu.Lock()
	write := p.entryLocked(key)
	if write.begun {
		write = &finalWrite{done: make(chan struct{})}
		p.writes[key] = write
	}
	write.begun, write.at = true, time.Now()
	write.observation = record.LaunchRead{At: read.At, StableSince: read.StableSince}
	p.mu.Unlock()
	return func() {
		p.mu.Lock()
		write.ended, write.at = true, time.Now()
		p.mu.Unlock()
		close(write.done)
	}
}

func (p *pendingFinals) covers(key record.LaunchKey, boundary time.Time) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	write := p.writes[key]
	return write != nil && write.begun && write.observation.FinalCovers(boundary)
}

func (p *pendingFinals) startedWrite(key record.LaunchKey) (keptWrite, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	write := p.writes[key]
	if write == nil || !write.begun {
		return keptWrite{}, false
	}
	return keptWrite{key: key, done: write.done}, true
}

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

func (p *pendingFinals) expect(key record.LaunchKey) keptWrite {
	p.mu.Lock()
	defer p.mu.Unlock()
	return keptWrite{key: key, done: p.entryLocked(key).done}
}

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

const streamDrainBound = 5 * time.Second

func (s *supervision) awaitStream(ctx context.Context, token claim.Token) {
	s.awaitStreamWithin(ctx, token, streamDrainBound)
}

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

func (s *supervisor) count() int {
	return len(s.supervised())
}

func (s *supervisor) supervised() []*supervise.Machine {
	if held := s.all.Load(); held != nil {
		return slices.Clip(*held)
	}
	return nil
}

func (s *supervisor) writeOwedWorkerEvents(ctx context.Context) {
	for _, m := range s.supervised() {
		m.WriteOwedWorkerEvents(ctx)
	}
}

func (s *supervisor) supervisedMachine(token claim.Token) (*supervise.Machine, bool) {
	m, ok := s.supervisedMember(token)
	if !ok {
		return nil, false
	}
	return m.machine, true
}

func (s *supervisor) halt() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopped = true
	for _, m := range s.everyMember {
		m.inbox.close()
	}
}

func (s *supervisor) stop() {
	s.halt()
	s.feeding.Wait()
}

func (s *supervisor) wait() {
	for _, m := range s.supervised() {
		m.Wait()
	}
}

// When the pending write rolls back, the durable row alone still names the
// incumbent. A retired sandbox child cannot use that row to keep serving.
func (s *supervisor) watchHarness(c supervise.Claim) runtime.HarnessObservation {
	h := c.BoundHarness
	owners, ok := s.deps.Runtime.(runtime.HarnessOwners)
	if !ok || h == nil || c.Locator == nil || h.Target.Sandbox == nil || c.Locator.Sandbox == nil ||
		h.Target.Claim != c.Token || h.Target.Incarnation != c.Locator.Incarnation ||
		*h.Target.Sandbox != *c.Locator.Sandbox || c.Generation != h.Target.Sandbox.Generation {
		return runtime.HarnessObservation{}
	}
	proof := owners.WatchHarness(*h)
	if proof.Terminal || !proof.Current() {
		return runtime.HarnessObservation{}
	}
	return proof
}

func (s *supervisor) watchIncumbent(loc runtime.Locator) runtime.HarnessObservation {
	owners, ok := s.deps.Runtime.(runtime.GenerationWatcher)
	if !ok {
		return runtime.HarnessObservation{}
	}
	return owners.WatchGeneration(loc)
}

func (s *supervisor) publishedBoot(token claim.Token) (supervise.Claim, bool) {
	m, ok := s.supervisedMachine(token)
	if !ok || m == nil {
		return supervise.Claim{}, false
	}
	return m.Published(), true
}

func (s *supervisor) servingBoot(c supervise.Claim) bool {
	if c.Handoff != nil {
		return false
	}
	if c.Locator == nil || c.Locator.Sandbox == nil {
		if c.BoundHarness != nil {
			return false
		}
		live, ok := s.publishedBoot(c.Token)
		if !ok {
			// The resolver waits for restore and resolves a second time before
			// binding. Only the initial lookup can precede machine creation.
			select {
			case <-s.restored:
				return false
			default:
				return true
			}
		}
		return supervise.SameClaimOwner(c, live)
	}
	select {
	case <-s.restored:
	default:
		return false
	}
	m, ok := s.supervisedMachine(c.Token)
	if !ok || m == nil {
		return false
	}
	live := m.Published()
	owners, ok := s.deps.Runtime.(runtime.HarnessOwners)
	if !ok || !supervise.SameClaimOwner(c, live) || live.Handoff != nil || live.Locator == nil || live.Locator.Incarnation != c.Locator.Incarnation ||
		live.Generation != c.Generation || c.Generation != c.Locator.Sandbox.Generation {
		return false
	}
	if h := c.BoundHarness; h != nil {
		bound := live.BoundHarness
		if bound == nil || bound.Command != h.Command || bound.Launcher != h.Launcher || bound.Credential != h.Credential ||
			!slices.Equal(bound.Commitment, h.Commitment) || !slices.Equal(live.BootTokenHash, c.BootTokenHash) {
			return false
		}
		return s.watchHarness(c).Current()
	}
	return live.BoundHarness == nil && slices.Equal(live.BootTokenHash, c.BootTokenHash) && owners.ServingGeneration(*c.Locator)
}

func (s *supervisor) awaitingHarness(raw string) *runtime.HelloPermit {
	select {
	case <-s.restored:
	default:
		return nil
	}
	owners, ok := s.deps.Runtime.(runtime.HarnessStarts)
	if !ok || s.ctx.Err() != nil {
		return nil
	}
	for _, m := range s.supervised() {
		c := m.Published()
		if p := c.AwaitHarness(raw, owners); p != nil {
			admit, bounded := p.Admit, p.AdmitContext
			p.AdmitContext = func(ctx context.Context, apply func() bool) bool {
				check := func() bool {
					live := m.Published()
					return ctx.Err() == nil && s.ctx.Err() == nil && slices.Contains(s.supervised(), m) && live.Token == c.Token && live.Generation == c.Generation &&
						live.Handoff != nil && live.BoundHarness == nil && !live.Over && !live.StopHolds() &&
						live.State == supervise.StateLaunching && live.Locator == nil && len(live.BootTokenHash) == 0 &&
						len(live.CapabilityHash) == 0 && live.Session == c.Session && live.SessionFile == c.SessionFile &&
						live.Handoff.Command == c.Handoff.Command && slices.Equal(live.Handoff.Commitment, c.Handoff.Commitment) && apply()
				}
				if bounded != nil {
					return bounded(ctx, check)
				}
				return admit(check)
			}
			p.Admit = func(apply func() bool) bool { return p.AdmitContext(context.Background(), apply) }
			return p
		}
	}
	return nil
}

func (s *supervisor) helloResolver(tokens *api.BootTokens, timeout time.Duration) stream.HelloResolver {
	resolve := func(bootToken string) (api.BootToken, bool, error) {
		ctx, cancel := context.WithTimeout(pg.Worker(s.ctx, pg.ClassSupervise), timeout)
		defer cancel()
		launch, known, err := tokens.ResolveHello(ctx, bootToken)
		if err != nil || known {
			return launch, known, err
		}
		select {
		case <-s.restored:
		default:
			return api.BootToken{}, false, nil
		}
		for _, m := range s.supervised() {
			if !m.Published().MatchesHarness(bootToken) {
				continue
			}
			if err := m.RecoverHarness(ctx, bootToken); err != nil {
				return api.BootToken{}, false, err
			}
			return tokens.Resolve(ctx, bootToken)
		}
		return api.BootToken{}, false, nil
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
		if checker, ok := s.deps.Runtime.(runtime.PaneUserHelloChecker); ok {
			if err := checker.CheckPaneUserHello(launch.Claim); err != nil {
				return "", 0, false, false, err
			}
		}
		return launch.Claim, launch.Generation, launch.Stale, true, nil
	}
}

func (s *supervisor) recordTaskScopeEnd(ctx context.Context, token claim.Token, generation uint64, pid int) error {
	verifier, ok := s.deps.Runtime.(interface {
		VerifyTaskScopePeer(context.Context, runtime.Locator, int) error
	})
	if !ok {
		return errors.New("the runtime cannot verify the task scope's Unix peer")
	}
	ctx = pg.Worker(ctx, pg.ClassSupervise)
	launches, err := s.store.TaskProcessLaunches(ctx, token, generation)
	if err != nil {
		return err
	}
	recorded := false
	for _, launch := range launches {
		if launch.ProcessLocator == nil || !isOutsideTaskLaunch(launch) {
			continue
		}
		loc := *launch.ProcessLocator
		if err := verifier.VerifyTaskScopePeer(ctx, loc, pid); err != nil {
			return err
		}
		if err := s.store.RecordTaskScopeEnd(ctx, launch, runtime.Observation{
			Locator: loc, Kind: runtime.Gone, At: s.deps.Clock.Now(),
		}); err != nil {
			return err
		}
		recorded = true
	}
	if !recorded {
		return store.ErrTaskCustodyChanged
	}
	return nil
}

func superviseEvent(ev stream.Event) (supervise.Event, error) {
	switch ev := ev.(type) {
	case stream.Hello:
		hello := supervise.StreamHello{Claim: ev.Claim, Generation: ev.Generation, TurnEnds: ev.TurnEnds, Permit: ev.Permit}
		if ev.AgentSecrets != nil {
			hello.AgentSecrets = &supervise.AgentSecretsIdentity{Thumbprint: ev.AgentSecrets.Thumbprint, PodToken: ev.AgentSecrets.PodToken}
		}
		return hello, nil
	case stream.TurnStart:
		return supervise.StreamTurnStart{Permit: ev.Permit, Claim: ev.Claim, DeliveryID: ev.DeliveryID}, nil
	case stream.TurnEnd:
		return supervise.StreamTurnEnd{Permit: ev.Permit, Claim: ev.Claim, Number: ev.Number, Generation: ev.Generation}, nil
	case stream.ToolStep:
		return supervise.StreamToolStep{Claim: ev.Claim, Tool: ev.Tool, CallID: ev.CallID,
			ArgsBytes: ev.ArgsBytes, ArgsHash: ev.ArgsHash, End: ev.End, ConnSequence: ev.ConnSequence}, nil
	case stream.PromptResult:
		return supervise.StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID,
			AgentInvoked: ev.AgentInvoked, Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable,
			HTTPStatus: ev.HTTPStatus, Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome,
			TurnSequence: ev.TurnSequence, Generation: ev.Generation}, nil
	case stream.LateRefusal:
		return supervise.StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID, Error: ev.Error, Outcome: ev.Outcome,
			Replayed: ev.Replayed, Unanswered: ev.Unanswered, ConnSequence: ev.ConnSequence}, nil
	case stream.Answered:
		return supervise.StreamAnswered{Claim: ev.Claim, Model: shimwire.ModelName(ev.Provider, ev.Model),
			Generation: ev.Generation, ConnSequence: ev.ConnSequence}, nil
	case stream.Closed:
		return supervise.StreamClosed{Claim: ev.Claim}, nil
	}
	return nil, fmt.Errorf("worker stream: no supervise event for a %T", ev)
}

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

func knownClaims(claims []supervise.Claim, unread map[claim.Token]bool) []runtime.Known {
	known := make([]runtime.Known, 0, max(0, len(claims)-len(unread)))
	for _, c := range claims {
		if !unread[c.Token] {
			entry := runtime.Known{Claim: c.Token, Locator: c.Locator}
			if entry.Locator == nil && c.Handoff != nil {
				entry.Locator = &c.Handoff.Target
			}
			if c.Locator != nil && c.Locator.Runtime == runtime.RuntimeTmux && c.SessionRun.Backend == runtime.BackendCodex {
				entry.Backend, entry.Generation = c.SessionRun.Backend, c.Generation
			}
			known = append(known, entry)
		}
	}
	return known
}

type inbox struct {
	mu     sync.Mutex
	items  []inboxItem
	closed bool
	wake   chan struct{}
}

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

func (s *supervisor) claimView(token claim.Token) (supervise.Claim, bool) {
	m, held := s.supervisedMachine(token)
	if !held {
		return supervise.Claim{}, false
	}
	return m.View().Claim, true
}
