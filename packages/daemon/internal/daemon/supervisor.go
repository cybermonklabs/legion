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
	streamOrdered   func(context.Context) bool
	pumping         atomic.Bool

	mu               sync.RWMutex
	stopped          bool
	keepOverMachines bool
	feeding          sync.WaitGroup
	members          sync.Map
	all              atomic.Pointer[[]*supervise.Machine]
	loading          map[claim.Token]chan struct{}
	overMoves        uint64
}

type member struct {
	token   claim.Token
	machine *supervise.Machine
	inbox   *inbox
	pins    int

	ingressMu     sync.Mutex
	ingressSeq    uint64
	ingress       [3]memberIngress
	ingressActive memberIngress
	ingressDone   chan struct{}
}

type memberIngress struct {
	order       uint64
	ctx         context.Context
	event       supervise.Event
	generation  uint64
	incarnation string
	ready       func() *supervise.RefreshCredit
	result      func(bool)
}

func newSupervisor(ctx context.Context, st *store.Store, project, dispatchProject, stateDir string, log *slog.Logger) *supervisor {
	return &supervisor{
		ctx: ctx, store: st, project: project, dispatchProject: dispatchProject, stateDir: stateDir, log: log,
		restored:  make(chan struct{}),
		claimCall: plan{}.claimCall,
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

func (s *supervisor) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	return s.store.ReadClaim(ctx, token)
}

func (s *supervisor) Step(ctx context.Context, token claim.Token) (supervise.StepRecord, error) {
	return s.store.ClaimStep(ctx, token)
}

func (s *supervisor) restore(ctx context.Context, claims []supervise.Claim) ([]claim.Token, error) {
	var unfinished []claim.Token
	for i, c := range claims {
		if err := ctx.Err(); err != nil {
			return nil, err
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
			if err != nil {
				return nil, err
			}
			c.Over = over
			claims[i] = c
		}
		if enrollment != nil {
			go supervise.RevokeEnrollment(s.ctx, s.deps, s.log.With("claim", string(c.Token)), *enrollment)
		}
		if unfinishedLaunch {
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
	m.OnTimerPost(func(ev supervise.Timer) {
		c := m.Published()
		s.queueIngress(held, memberIngress{ctx: s.ctx, event: ev, generation: ev.Generation, incarnation: claimIncarnation(c)}, true)
	})
	m.OnRefreshPost(func(ev supervise.StalePlugin) {
		s.queueIngress(held, memberIngress{ctx: s.ctx, event: ev, generation: ev.Generation, incarnation: ev.Incarnation}, true)
	})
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
		defer func() {
			s.waitIngress(held)
			m.StopTimers()
		}()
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
			if timer, ok := ev.(supervise.Timer); ok {
				m.HandleTimer(timer)
				continue
			}
			if err := m.Handle(working, ev); err != nil {
				s.decisionFailed(token, fmt.Sprintf("%T", ev), err, "supervise: an event failed")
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
	return m.inbox.put(ev)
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

func (s *supervisor) liveMemberLocked(held *member) bool {
	current, ok := s.supervisedMember(held.token)
	if s.stopped || s.ctx.Err() != nil || !ok || current != held {
		return false
	}
	select {
	case <-held.inbox.done:
		return false
	default:
		return true
	}
}

func (s *supervisor) orderedMember(ctx context.Context, held *member, post func() bool) bool {
	s.mu.RLock()
	live := s.liveMemberLocked(held)
	s.mu.RUnlock()
	if !live || ctx.Err() != nil {
		return false
	}
	if s.streamOrdered == nil && s.streamPassed != nil {
		return false
	}
	if s.streamOrdered != nil && !s.streamOrdered(ctx) {
		return false
	}
	s.mu.RLock()
	live = ctx.Err() == nil && s.liveMemberLocked(held)
	s.mu.RUnlock()
	return live && post()
}

func claimIncarnation(c supervise.Claim) string {
	if c.Locator == nil {
		return ""
	}
	return c.Locator.Incarnation
}

func (s *supervisor) postRefresh(ctx context.Context, c supervise.Claim, trigger string, ready func() *supervise.RefreshCredit, result func(bool)) bool {
	s.mu.RLock()
	held, ok := s.supervisedMember(c.Token)
	live := ok && s.liveMemberLocked(held)
	s.mu.RUnlock()
	if ctx.Err() != nil || !live {
		if result != nil {
			result(false)
		}
		return false
	}
	ev := supervise.StalePlugin{Claim: c.Token, Trigger: trigger, Generation: c.Generation, Incarnation: claimIncarnation(c)}
	return s.queueIngress(held, memberIngress{ctx: ctx, event: ev, generation: c.Generation, incarnation: ev.Incarnation, ready: ready, result: result}, false)
}

func sameIngress(a, b memberIngress) bool {
	if a.event == nil {
		return false
	}
	if timer, ok := a.event.(supervise.Timer); ok {
		next, timed := b.event.(supervise.Timer)
		return timed && timer.Kind == next.Kind && timer.Seq >= next.Seq
	}
	if a.generation != b.generation || a.incarnation != b.incarnation {
		return false
	}
	_, stale := b.event.(supervise.StalePlugin)
	return stale
}

func (s *supervisor) queueIngress(held *member, request memberIngress, asynchronous bool) bool {
	if !asynchronous && s.streamOrdered == nil && s.streamPassed == nil {
		return s.decideIngress(held, request)
	}
	held.ingressMu.Lock()
	select {
	case <-held.inbox.done:
		held.ingressMu.Unlock()
		if request.result != nil {
			request.result(false)
		}
		return false
	default:
	}
	slot := 2
	if timer, ok := request.event.(supervise.Timer); ok {
		slot = 0
		if timer.Kind == supervise.TimerPause {
			slot = 1
		}
	}
	if sameIngress(held.ingress[slot], request) || sameIngress(held.ingressActive, request) {
		held.ingressMu.Unlock()
		if request.result != nil {
			request.result(false)
		}
		return true
	}
	dropped := held.ingress[slot].result
	held.ingressSeq++
	request.order = held.ingressSeq
	held.ingress[slot] = request
	if held.ingressDone == nil {
		held.ingressDone = make(chan struct{})
		go s.runIngress(held)
	}
	held.ingressMu.Unlock()
	if dropped != nil {
		dropped(false)
	}
	return true
}

func (s *supervisor) runIngress(held *member) {
	for {
		held.ingressMu.Lock()
		slot := -1
		for i, request := range held.ingress {
			if request.order != 0 && (slot == -1 || request.order < held.ingress[slot].order) {
				slot = i
			}
		}
		if slot == -1 {
			held.ingressActive = memberIngress{}
			close(held.ingressDone)
			held.ingressDone = nil
			held.ingressMu.Unlock()
			return
		}
		request := held.ingress[slot]
		held.ingressActive, held.ingress[slot] = request, memberIngress{}
		held.ingressMu.Unlock()
		s.decideIngress(held, request)
		held.ingressMu.Lock()
		held.ingressActive = memberIngress{}
		held.ingressMu.Unlock()
	}
}

func (s *supervisor) decideIngress(held *member, request memberIngress) bool {
	ctx, cancel := context.WithTimeout(request.ctx, streamDrainBound)
	defer cancel()
	stop := context.AfterFunc(held.inbox.ctx, cancel)
	defer stop()
	timer, timed := request.event.(supervise.Timer)
	probe := !timed || held.machine.TimerNeedsRefreshProof(ctx, timer)
	posted := s.refreshIngress(ctx, held, request, probe)
	if timed && !posted {
		s.mu.RLock()
		live := s.liveMemberLocked(held)
		s.mu.RUnlock()
		if live {
			retry, endRetry := context.WithTimeout(s.ctx, streamDrainBound)
			held.machine.RetryTimer(retry, timer)
			endRetry()
		}
	}
	if request.result != nil {
		request.result(posted)
	}
	return posted
}

func (s *supervisor) waitIngress(held *member) {
	held.ingressMu.Lock()
	done := held.ingressDone
	held.ingressMu.Unlock()
	if done != nil {
		<-done
	}
}

func (s *supervisor) refreshIngress(ctx context.Context, held *member, request memberIngress, probe bool) bool {
	return s.refreshOrdered(ctx, held, request, probe, func(captured runtime.Conn, sequence uint64, streaming bool) bool {
		ev := request.event
		switch proven := ev.(type) {
		case supervise.Timer:
			if streaming {
				return false
			}
			proven.ProofConn, proven.ProofSequence = captured, sequence
			ev = proven
		case supervise.StalePlugin:
			proven.ProofConn, proven.ProofSequence = captured, sequence
			if streaming {
				proven.HoldOnly = true
			} else if request.ready != nil {
				proven.Credit = request.ready()
				if proven.Credit == nil {
					return false
				}
			}
			ev = proven
		}
		return held.inbox.put(ev)
	})
}

func (s *supervisor) refreshOrdered(ctx context.Context, held *member, request memberIngress, probe bool,
	post func(runtime.Conn, uint64, bool) bool) bool {
	matches := func() bool {
		c := held.machine.Published()
		return c.Generation == request.generation && claimIncarnation(c) == request.incarnation
	}
	if !matches() {
		return false
	}
	var captured runtime.Conn
	var sequence uint64
	streaming := false
	c := held.machine.Published()
	if probe && c.Locator != nil && c.ProcessEndedAt().IsZero() && !claim.IsController(c.Role, c.Issue, c.Tree) {
		var ok bool
		captured, ok = s.deps.Conns.Conn(held.token)
		if !ok {
			return false
		}
		sequence = captured.Sequence()
		rpc, cancel := context.WithTimeout(ctx, s.deps.Timeouts.RPC)
		state, err := captured.GetState(rpc)
		cancel()
		if err != nil {
			return false
		}
		streaming = state.IsStreaming
	}
	return s.orderedMember(ctx, held, func() bool {
		if !matches() {
			return false
		}
		if captured != nil {
			current, ok := s.deps.Conns.Conn(held.token)
			if !ok || current != captured || current.Sequence() != sequence {
				return false
			}
		}
		return post(captured, sequence, streaming)
	})
}

func (s *supervisor) registrationOrdered(ctx context.Context, machine *supervise.Machine) *supervise.RegistrationProof {
	s.mu.RLock()
	held, ok := s.supervisedMember(machine.Published().Token)
	live := ok && held.machine == machine && s.liveMemberLocked(held)
	s.mu.RUnlock()
	if !live {
		return nil
	}
	waiting, cancel := context.WithTimeout(ctx, streamDrainBound)
	defer cancel()
	done := make(chan struct{})
	c := machine.Published()
	if c.Locator == nil {
		return nil
	}
	request := memberIngress{generation: c.Generation, incarnation: claimIncarnation(c)}
	var captured runtime.Conn
	var sequence uint64
	if !s.refreshOrdered(waiting, held, request, true, func(conn runtime.Conn, seq uint64, streaming bool) bool {
		if streaming {
			return false
		}
		captured, sequence = conn, seq
		return held.inbox.mark(done)
	}) {
		return nil
	}
	select {
	case <-done:
	case <-waiting.Done():
		return nil
	case <-s.ctx.Done():
		return nil
	case <-held.inbox.done:
		return nil
	}
	s.mu.RLock()
	live = s.liveMemberLocked(held)
	s.mu.RUnlock()
	now := machine.Published()
	if waiting.Err() != nil || !live || now.Generation != c.Generation || claimIncarnation(now) != request.incarnation {
		return nil
	}
	if captured != nil {
		current, ok := s.deps.Conns.Conn(held.token)
		if !ok || current != captured || current.Sequence() != sequence {
			return nil
		}
	}
	return &supervise.RegistrationProof{Generation: c.Generation, Incarnation: request.incarnation, Connection: captured, Sequence: sequence}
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
}

const finalsKept = 10 * time.Minute

type keptWrite struct {
	key  record.LaunchKey
	done <-chan struct{}
}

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

func (p *pendingFinals) started(key record.LaunchKey) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	write := p.writes[key]
	return write != nil && write.begun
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

func (s *supervisor) helloResolver(tokens *api.BootTokens, timeout time.Duration) stream.HelloResolver {
	resolve := func(bootToken string) (api.BootToken, bool, error) {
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
		if checker, ok := s.deps.Runtime.(runtime.PaneUserHelloChecker); ok {
			if err := checker.CheckPaneUserHello(launch.Claim); err != nil {
				return "", 0, false, false, err
			}
		}
		return launch.Claim, launch.Generation, launch.Stale, true, nil
	}
}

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
		return supervise.StreamPromptResult{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID,
			AgentInvoked: ev.AgentInvoked, Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable,
			HTTPStatus: ev.HTTPStatus, Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome,
			TurnSequence: ev.TurnSequence, Generation: ev.Generation}, nil
	case stream.LateRefusal:
		return supervise.StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, SendID: ev.SendID, Error: ev.Error, Outcome: ev.Outcome,
			Replayed: ev.Replayed, Unanswered: ev.Unanswered, ConnSequence: ev.ConnSequence}, nil
	case stream.Answered:
		return supervise.StreamAnswered{Claim: ev.Claim, Model: shimwire.ModelName(ev.Provider, ev.Model), Generation: ev.Generation}, nil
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
	done   chan struct{}
	ctx    context.Context
	cancel context.CancelFunc
}

type inboxItem struct {
	ev      supervise.Event
	drained chan<- struct{}
}

func newInbox() *inbox {
	ctx, cancel := context.WithCancel(context.Background())
	return &inbox{wake: make(chan struct{}, 1), done: make(chan struct{}), ctx: ctx, cancel: cancel}
}

func (b *inbox) put(ev supervise.Event) bool {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		if stale, ok := ev.(supervise.StalePlugin); ok {
			stale.Credit.Release()
		}
		return false
	}
	b.items = append(b.items, inboxItem{ev: ev})
	b.mu.Unlock()
	b.signal()
	return true
}

func (b *inbox) mark(done chan<- struct{}) bool {
	b.mu.Lock()
	if b.closed {
		b.mu.Unlock()
		close(done)
		return false
	}
	b.items = append(b.items, inboxItem{drained: done})
	b.mu.Unlock()
	b.signal()
	return true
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
	if b.closed {
		b.mu.Unlock()
		return
	}
	b.closed = true
	b.cancel()
	close(b.done)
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
