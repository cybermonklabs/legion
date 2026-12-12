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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wakepace"
)

var _ api.Supervisor = (*supervisor)(nil)

// supervisor is the daemon's claims: one machine per claim, each fed its events on a goroutine of
// its own. A machine holds its lock through the runtime call a decision makes — a stop waits out
// its grace — so one claim's stop must never hold another claim's hello.
type supervisor struct {
	// ctx is the machines' own work: their timers, their sends, and every event fed to them.
	ctx             context.Context
	deps            supervise.Deps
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

	mu                  sync.RWMutex
	stopped             bool
	keepRetiredMachines bool // parity tests only; set before supervision starts
	feeding             sync.WaitGroup
	// members and issues contain only machines still supervised. Readers use immutable snapshots
	// so a decision holding a machine lock never takes mu.
	members sync.Map
	issues  sync.Map
	// all is a copy-on-write snapshot of supervised machines, in creation order.
	all atomic.Pointer[[]*supervise.Machine]
	// loading serializes a token's store read or admission without holding mu over I/O.
	loading map[claim.Token]chan struct{}
	// keptPlaces holds only stopped claims that kept a waiting launch's position, until the
	// claim is loaded again or this daemon stops. It never holds a machine or its feeder.
	keptPlaces map[claim.Token]wakepace.KeptPlace
}

// issueMembers holds an immutable snapshot of the members of one issue.
type issueMembers struct {
	members atomic.Pointer[[]*member]
}

// member is one claim's machine, its event queue, and its lookup pins.
type member struct {
	token   claim.Token
	machine *supervise.Machine
	inbox   *inbox
	issue   string
	pins    int // protected by supervisor.mu
}

func newSupervisor(ctx context.Context, st *store.Store, project, dispatchProject, stateDir string, log *slog.Logger) *supervisor {
	return &supervisor{
		ctx: ctx, store: st, project: project, dispatchProject: dispatchProject, stateDir: stateDir, log: log,
		restored: make(chan struct{}),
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

func (s *supervisor) issueMembers(issue string) []*member {
	group, ok := s.issues.Load(issue)
	if !ok {
		return nil
	}
	if members := group.(*issueMembers).members.Load(); members != nil {
		return *members
	}
	return nil
}

// addIssueLocked and removeIssueLocked replace snapshots while holding s.mu.
func (s *supervisor) addIssueLocked(held *member) {
	if held.issue == "" {
		return
	}
	raw, _ := s.issues.LoadOrStore(held.issue, &issueMembers{})
	group := raw.(*issueMembers)
	var old []*member
	if members := group.members.Load(); members != nil {
		old = *members
	}
	next := make([]*member, len(old)+1)
	copy(next, old)
	next[len(old)] = held
	group.members.Store(&next)
}

func (s *supervisor) removeIssueLocked(held *member) {
	raw, ok := s.issues.Load(held.issue)
	if !ok {
		return
	}
	group := raw.(*issueMembers)
	old := group.members.Load()
	if old == nil {
		return
	}
	next := make([]*member, 0, len(*old)-1)
	for _, member := range *old {
		if member != held {
			next = append(next, member)
		}
	}
	if len(next) == 0 {
		s.issues.Delete(held.issue)
		return
	}
	group.members.Store(&next)
}

// Machine is the claim's machine, if the daemon supervises the claim.
func (s *supervisor) Machine(token claim.Token) (*supervise.Machine, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.supervisedMachine(token)
}

// claimInTurn names a claim of issue other than except whose turn or send holds a phase task's
// adoption of the working copy the issue's roles share (supervise's Deps.IssueInTurn). An
// architect's live turn does not hold adoption: it can supervise the phase while its worker runs.
// Every other role's StateWorking does hold it. Every role's send in flight still holds it
// (supervise.ClaimView.SendInFlight): the prompt is on its way and the adoption it goes behind may
// be rewriting the shared working copy now. Without that guard two phase tasks to two roles of one
// issue each read the other as idle and adopt together, and a turn's end
// wakes a held claim whose own next send has already started.
//
// It reads each machine's published claim rather than any record of turns kept beside them, and
// it iterates the lock-free snapshot of the machines (supervised) rather than taking s.mu:
// publishing takes a machine's own lock, OnDurableState takes s.mu and then every machine's, and a
// reader here holding s.mu while a machine decides would be those two locks taken in both orders.
// View never waits on the decision a machine is making either, so answering this can never be
// held up by another claim's launch or stop.
func (s *supervisor) claimInTurn(issue string, except claim.Token) (claim.Token, bool) {
	if issue == "" {
		return "", false
	}
	for _, held := range s.issueMembers(issue) {
		view := held.machine.View()
		if view.Token == except || view.Issue != issue {
			continue
		}
		if view.SendInFlight || (view.Role != claim.RoleArchitect && view.State == supervise.StateWorking) {
			return view.Token, true
		}
	}
	return "", false
}

// claimBackgroundWork answers supervise's Deps.IssueBackgroundWork for issue, the asking claim
// included. Each claim's report is read at the launch it runs now (Deps.ClaimActivity), where the
// activity route writes it. A report of running work holds from when it was read until a later
// report of the same launch says nothing runs, whatever turns came between: a pane sends nothing
// while its jobs are unchanged. A claim whose process cannot run (RunsNothing, ProcessGone, or
// DeathCharged, which a restart keeps) is passed over, though the store keeps its report until
// its relaunch is written.
//
// With no running report, the first claim still owed its last turn's report (awaitsTurnReport)
// holds from that turn's end, marked AwaitingReport, until that end plus turnEndReportGrace
// (RetryAt), where the waiting machine decides its adoption again (supervise's
// TimerAdoptionRetry): awaitsTurnReport, read on that machine's clock, no longer holds there.
func (s *supervisor) claimBackgroundWork(ctx context.Context, issue string) (supervise.AdoptionBackgroundHold, error) {
	var awaiting supervise.AdoptionBackgroundHold
	if issue == "" || s.deps.ClaimActivity == nil {
		return awaiting, nil
	}
	now := s.deps.Clock.Now()
	for _, held := range s.issueMembers(issue) {
		c := held.machine.Published()
		if c.Issue != issue || c.RunsNothing() || c.ProcessGone || c.DeathCharged {
			continue
		}
		report, held, err := s.deps.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil {
			return supervise.AdoptionBackgroundHold{}, err
		}
		if held && report.Background {
			return supervise.AdoptionBackgroundHold{Holder: c.Token, HolderGeneration: c.Generation, Kinds: report.Kinds, Since: report.At}, nil
		}
		if awaiting.Holder == "" && awaitsTurnReport(&c, report.At, now) {
			awaiting = supervise.AdoptionBackgroundHold{Holder: c.Token, HolderGeneration: c.Generation, Since: c.LastTurnEnd,
				AwaitingReport: true, RetryAt: c.LastTurnEnd.Add(turnEndReportGrace)}
		}
	}
	return awaiting, nil
}

// turnEndReportBound is the allowance the hosts give a turn-end report: a report read this long
// before the daemon dated the turn's end can still be that end's.
const turnEndReportBound = 3 * time.Second

// turnEndReportGrace allows two 5 s Oh My Pi activity samples plus turnEndReportBound. It bounds
// the adoption wait for a missing report, not how long a report can take: the hold lapses at the
// end of it (AdoptionBackgroundHold.RetryAt). A running report, if one arrives, has no grace
// deadline.
const turnEndReportGrace = 2*5*time.Second + turnEndReportBound

// awaitsTurnReport is whether c's last turn, begun after its agent last said it was ready
// (Claim.LastReady) and closed less than turnEndReportGrace before now, has no report read at or
// after its settle: its end less turnEndReportBound, but no earlier than its start. A report read
// inside the turn before that says nothing of a job the turn started last. A turn still open is
// not owed one, and neither is a turn of an earlier launch: a death dates the end of the turn it
// cut off (supervise's chargeDeath), and the relaunched process runs nothing the dead one began.
func awaitsTurnReport(c *supervise.Claim, reportedAt, now time.Time) bool {
	start, open := c.OpenTurn()
	if open || !start.After(c.LastReady) || now.Sub(c.LastTurnEnd) >= turnEndReportGrace {
		return false
	}
	settle := c.LastTurnEnd.Add(-turnEndReportBound)
	if settle.Before(start) {
		settle = start
	}
	return claim.ReadSessionWork(reportedAt, settle, false) == claim.WorkUnreported
}

// wakeIssue tells the issue's other claims that token's turn has ended, once token's own machine
// has recorded that end: a claim holding a task it would not adopt the shared working copy for
// can send it now (supervise's IssueTurnEnded). It is posted after the machine's decision rather
// than beside it, because a claim woken before that decision published its end would read the
// turn as still running and hold the task until the next sweep. The end is the agent's own
// agent_end, or its answer to the sweep's question that it is in no prompt, which ends a turn a
// busy answer recorded or a restored claim's turn an earlier daemon saw start (supervise's
// askTurnOver): the feed (add) posts this for every decision that recorded an end, which the
// machine counts (supervise.Machine.TurnsEnded).
func (s *supervisor) wakeIssue(token claim.Token) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.stopped {
		return
	}
	ended, ok := s.supervisedMember(token)
	if !ok || ended.issue == "" {
		return
	}
	for _, held := range s.issueMembers(ended.issue) {
		if held.token != token {
			held.inbox.put(supervise.IssueTurnEnded{Claim: held.token})
		}
	}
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

// MachineOf pins a supervised machine or reconstructs it from this project's stored claim.
func (s *supervisor) MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error) {
	m, release, found, _, err := s.acquire(ctx, token, nil, "")
	return m, release, found, err
}

// acquire shares one token's read or admission between Create and MachineOf.
func (s *supervisor) acquire(ctx context.Context, token claim.Token, create *supervise.Claim, rolePrompt string) (*supervise.Machine, func(), bool, bool, error) {
	for {
		s.mu.Lock()
		if s.stopped {
			s.mu.Unlock()
			return nil, nil, false, false, errors.New("the daemon is stopping")
		}
		if held, ok := s.supervisedMember(token); ok {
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
			if kept, ok := s.keptPlaces[token]; ok {
				machine.RestoreKeptPlace(kept)
				delete(s.keptPlaces, token)
			}
			s.add(token, machine)
			held, _ := s.supervisedMember(token)
			release = s.pinLocked(token, held)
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
	if s.keepRetiredMachines || held.pins != 0 {
		return
	}
	kept, evicted := held.machine.Evict()
	if !evicted {
		return
	}
	if !kept.IsZero() {
		if s.keptPlaces == nil {
			s.keptPlaces = make(map[claim.Token]wakepace.KeptPlace)
		}
		s.keptPlaces[token] = kept
	}
	s.members.Delete(token)
	s.removeIssueLocked(held)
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

// ShownClaims is the set shown by the operator's unfiltered list.
func (s *supervisor) ShownClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.ShownClaims(ctx, s.project, s.dispatchProject, time.Now().UTC())
}

// LiveClaims is every claim of this daemon's project that is not retired (store.LiveClaims).
func (s *supervisor) LiveClaims(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.LiveClaims(ctx, s.project)
}

// IssueClaims is every claim of issue under this daemon's project, in any state
// (store.IssueClaims).
func (s *supervisor) IssueClaims(ctx context.Context, issue string) ([]supervise.Claim, error) {
	return s.store.IssueClaims(ctx, s.project, issue)
}

// TreeLiveClaims is every claim of tree under this daemon's project that is not retired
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
// recorded — or a launch it released at boot and stopped before the relaunch wrote its next
// generation (supervise.Claim.ReleasedLaunch); supervise.Claim.UnfinishedLaunch reads both. Each
// is put back to launch_uncertain, which is what it is: the daemon cannot yet say whether a
// process runs for it. Every boot claim is normalized before the store and NewMachine see it, so
// state a claim holds only with a recorded process cannot survive a repair. Each repair is logged
// with the state it was stored in, and written back into claims, so the boot's later passes over
// them (refreshStalePlugins, replayTerminal) read it as restored rather than as a live claim with
// no process.
func (s *supervisor) restore(ctx context.Context, claims []supervise.Claim) ([]claim.Token, error) {
	var unfinished []claim.Token
	for i, c := range claims {
		// Before the repair below moves a ready, working or idle claim to launch_uncertain: the
		// start failure goes by the state the claim's agent last reached.
		dropped := supervise.DropStaleStartFailure(&c)
		repaired := c.UnfinishedLaunch()
		if repaired {
			s.log.Warn("supervise: restoring a launch the previous daemon did not finish as launch_uncertain; no process is recorded for it",
				"claim", c.Token, "stored", c.State, "generation", c.Generation)
			c.State = supervise.StateLaunchUncertain
		}
		enrollment, normalized := supervise.NormalizeClaim(&c)
		normalized = normalized || repaired || dropped
		if normalized {
			if err := s.deps.Store.PutClaim(ctx, supervise.StoredClaim(c)); err != nil {
				return nil, err
			}
			claims[i] = c
		}
		if enrollment != nil {
			go supervise.RevokeEnrollment(s.ctx, s.deps, s.log.With("claim", string(c.Token)), *enrollment)
		}
		if c.State == supervise.StateLaunchUncertain {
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
	held := &member{token: token, machine: m, inbox: queue, issue: m.Claim().Issue}
	s.members.Store(token, held)
	s.addIssueLocked(held)
	var all []*supervise.Machine
	if held := s.all.Load(); held != nil {
		all = *held
	}
	all = append(all, m)
	s.all.Store(&all)
	s.feeding.Add(1)
	// One claim's events are handled one at a time on this goroutine, beside every other
	// machine's, and each decision writes the claim through the store, so the machine works under
	// a hold mark of its own (store.ForConcurrentWorker): on the supervisor's one context the
	// first machine inside a transaction would have the pool refuse every other machine its first
	// connection.
	working := store.ForConcurrentWorker(s.ctx)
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
			ended := m.TurnsEnded()
			if err := m.Handle(working, ev); err != nil {
				s.decisionFailed(token, fmt.Sprintf("%T", ev), err, "supervise: an event failed")
			}
			// The turn is over and this machine has recorded that, so a claim of the same issue
			// holding a task it would not adopt their shared working copy for may send it now. The
			// agent's own end of a turn wakes the issue whatever the machine made of it, as it
			// always has; an end the sweep's question found (askTurnOver) arrives on an
			// observation or a hello, and is told by the count the decision moved.
			if _, end := ev.(supervise.StreamTurnEnd); end || m.TurnsEnded() != ended {
				s.wakeIssue(token)
			}
		}
	}()
}

// decisionFailed logs err, a decision on token's claim failing (what names it: the event its
// machine handled, or the release of an uncertain launch), as failed says: at Error, unless the
// daemon's stop ended it, which is no fault, since the next boot takes the claim up, or unless it
// answers only that the launch it ran was of a start whose work its issue left
// (supervise.StartLeftAlone), which suspended the claim with no process started and is no fault
// either: the machine wrote its own line (the boot's relaunch of a launch the previous daemon left,
// a project's resume letting out a launch its pause held). It reports whether the failure is a
// fault.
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
// posted before it (supervisor.drained). A launch's last model totals (stream.FinalTotals) are kept
// in the store (keepFinal). Every other event is the machine's own (superviseEvent).
func (s *supervision) pump() {
	for ev := range s.stream.Events() {
		if mark, ok := ev.(stream.Drained); ok {
			s.supervisor.drained(mark.Claim, mark.Done)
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

// keepFinalBound bounds the write of one launch's final totals (keepFinal).
const keepFinalBound = 30 * time.Second

// keepFinal keeps final, what a launch's shim counted as its harness exited, as the final totals
// of that launch (record.Store.KeepFinal). A step that the launch ended during reads them in the
// place of a read at its end. The write runs on a goroutine of its own, so the pump waits on no
// store. It is bounded by keepFinalBound, and a failure is logged. A step that needed the totals
// then says that it does not know its counts.
func (s *supervision) keepFinal(final stream.FinalTotals) {
	key := record.LaunchKey{Claim: final.Claim, Generation: final.Generation}
	read := record.LaunchRead{Totals: final.Totals, At: s.plan.totalsClock.Now()}
	go func() {
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(s.supervisor.ctx), keepFinalBound)
		defer cancel()
		if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().KeepFinal(ctx, tx, key, read)
		}); err != nil {
			s.log.Warn("worker stream: a launch's final totals were not kept, so a step it ended in does not know its counts",
				"claim", string(final.Claim), "generation", final.Generation, "error", err)
		}
	}()
}

// streamDrainBound bounds how long an agent's request waits for its claim's machine
// (supervision.awaitStream), and each read of an agent's totals before a fact (readTotals).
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
		// read takes a hold mark of its own (store.ForConcurrentWorker).
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(s.ctx), timeout)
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
			AgentInvoked: ev.AgentInvoked, Error: ev.Error, Retryable: ev.Retryable,
			HTTPStatus: ev.HTTPStatus, Provider: ev.Provider, Model: ev.Model, Code: ev.Code, Outcome: ev.Outcome}, nil
	case stream.LateRefusal:
		return supervise.StreamLateRefusal{Claim: ev.Claim, DeliveryID: ev.DeliveryID, Error: ev.Error, Outcome: ev.Outcome,
			Replayed: ev.Replayed, ConnSequence: ev.ConnSequence}, nil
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

// knownClaims is what the orphan sweep is told of: every claim that is not retired, with its
// process when one runs. A suspended or failed claim is known with no locator, so a runtime that
// deletes what belongs to no known claim leaves what such a claim still holds.
func knownClaims(claims []supervise.Claim) []runtime.Known {
	var known []runtime.Known
	for _, c := range claims {
		if c.State != supervise.StateRetired {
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
