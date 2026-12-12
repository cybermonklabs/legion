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
)

var _ api.Supervisor = (*supervisor)(nil)

// supervisor is the daemon's claims: one machine per claim, each fed its events on a goroutine of
// its own. A machine holds its lock through the runtime call a decision makes — a stop waits out
// its grace — so one claim's stop must never hold another claim's hello.
type supervisor struct {
	// ctx is the machines' own work: their timers, their sends, and every event fed to them.
	ctx      context.Context
	deps     supervise.Deps
	store    *store.Store
	project  string
	stateDir string
	log      *slog.Logger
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

	mu      sync.RWMutex
	stopped bool
	feeding sync.WaitGroup
	// members is each claim's member by its token (claim.Token to *member). add stores each member
	// once, under mu, and nothing deletes one, so a reader that holds mu sees no add while it reads;
	// supervisedMachine reads it without mu. A key written once and read many times is the use
	// sync.Map is made for.
	members sync.Map
	// all is every machine, in the order they were added, and nothing removes one. add, its one
	// writer, under mu, appends the new machine with append's own growth and stores the longer
	// list, so a boot that restores n claims copies O(n) pointers. An append into the list's spare
	// capacity writes past the length of every list a reader holds, and a reader reads no further
	// than its own list's length, so that write races with no read. Every reader but add reads the
	// list through supervised, without mu, which Create holds across Store.AdmitClaim; claimInTurn
	// has a second reason, since mu taken there would take mu and a machine's lock in both orders.
	all atomic.Pointer[[]*supervise.Machine]
}

// member is one claim's machine, the queue its events wait in, and the issue the claim is of.
type member struct {
	machine *supervise.Machine
	inbox   *inbox
	issue   string
}

func newSupervisor(ctx context.Context, st *store.Store, project, stateDir string, log *slog.Logger) *supervisor {
	return &supervisor{
		ctx: ctx, store: st, project: project, stateDir: stateDir, log: log,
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
	for _, machine := range s.supervised() {
		view := machine.View()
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
// while its jobs are unchanged. A claim whose launch does not count (Claim.CountsForBackground:
// RunsNothing, ProcessGone, or DeathCharged, which a restart keeps) is passed over, though the
// store keeps its report until its relaunch is written.
//
// With no running report, the first claim still owed its last turn's report (awaitsTurnReport)
// holds from that turn's end, marked AwaitingReport, until that end plus turnEndReportGrace
// (RetryAt), where the waiting machine decides its adoption again (supervise's
// TimerAdoptionRetry): awaitsTurnReport, read on that machine's clock, no longer holds there.
//
// recorded, the holder the asking task's hold names, is read first, then every other claim in the
// order of the supervised snapshot, for a running report and for an owed turn report alike. The
// snapshot itself is not reordered: a restart may restore the same running claims in another
// order, but not another episode. recorded is read only where the snapshot holds its machine, as
// the snapshot holds every claim the read reads.
func (s *supervisor) claimBackgroundWork(ctx context.Context, issue string, recorded claim.Token) (supervise.AdoptionBackgroundHold, error) {
	var awaiting supervise.AdoptionBackgroundHold
	if issue == "" || s.deps.ClaimActivity == nil {
		return awaiting, nil
	}
	now := s.deps.Clock.Now()
	machines := s.supervised()
	// read reads c's report. It is done with the hold of c's running work, or with the read's
	// error; otherwise it keeps c as awaiting where c is the first claim read still owed its last
	// turn's report, and the next claim is read.
	read := func(c *supervise.Claim) (hold supervise.AdoptionBackgroundHold, done bool, err error) {
		if c.Issue != issue || !c.CountsForBackground() {
			return hold, false, nil
		}
		report, held, err := s.deps.ClaimActivity(ctx, c.Token, c.Generation)
		if err != nil {
			return hold, true, err
		}
		if held && report.Background {
			return supervise.AdoptionBackgroundHold{Holder: c.Token, HolderGeneration: c.Generation, Kinds: report.Kinds, Since: report.At}, true, nil
		}
		if awaiting.Holder == "" && awaitsTurnReport(c, report.At, now) {
			awaiting = supervise.AdoptionBackgroundHold{Holder: c.Token, HolderGeneration: c.Generation, Since: c.LastTurnEnd,
				AwaitingReport: true, RetryAt: c.LastTurnEnd.Add(turnEndReportGrace)}
		}
		return hold, false, nil
	}
	if holder, ok := s.supervisedMember(recorded); ok && recorded != "" && slices.Contains(machines, holder.machine) {
		c := holder.machine.Published()
		if hold, done, err := read(&c); done {
			return hold, err
		}
	}
	for _, machine := range machines {
		c := machine.Published()
		if c.Token == recorded {
			continue
		}
		if hold, done, err := read(&c); done {
			return hold, err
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

// backgroundHoldRecipients is every supervised claim of issue whose published pending task
// records a background hold made by holder's launch generation (supervise.BackgroundHold), holder
// itself included where its own work held its own task: the claims an end of that hold makes read
// it again. It is the one statement of which claims a hold's end reaches, for the clearing report
// (activityStored), the holder's own end (backgroundLaunchEnded) and any other model's reaction to
// a hold's end, each of which supplies its own reaction. It reads each machine's published claim
// through the snapshot of the machines (supervised, supervise.Machine.Published) and takes no
// lock, so a caller may hold a machine's lock (backgroundLaunchEnded); the order is the order the
// claims were supervised in.
func (s *supervisor) backgroundHoldRecipients(issue string, holder claim.Token, generation uint64) []claim.Token {
	if issue == "" {
		return nil
	}
	var recipients []claim.Token
	for _, machine := range s.supervised() {
		c := machine.Published()
		if c.Issue != issue || c.Pending == nil {
			continue
		}
		if hold := c.Pending.BackgroundHold; hold != nil && hold.Holder == holder && hold.HolderGeneration == generation {
			recipients = append(recipients, c.Token)
		}
	}
	return recipients
}

// backgroundHoldClearedLine is the Info line of a stored report that no background work runs
// whose launch made recorded holds (activityStored): received is the daemon's clock read before
// the route's write and reported the report's own reading time, so the line dates the report's
// receipt and each decision it causes on the daemon's clock alone.
const backgroundHoldClearedLine = "supervise: a report that no background work runs ended the background holds it made; each held claim decides its task again"

// backgroundLaunchEndedLine is the Info line of a counted launch that stopped counting while its
// work held recorded holds (backgroundLaunchEnded).
const backgroundLaunchEndedLine = "supervise: the launch whose background work held phase tasks no longer counts; each held claim drops the hold"

// activityStored is the activity route's hook (api.Options.ActivityStored): the store took a
// report of holder's session at its launch generation, which the daemon received at received.
// It first finds each claim whose recorded hold that launch made (backgroundHoldRecipients), in
// memory and with no lock, and with none it returns, so a report of a launch that holds nothing
// costs the request no read of the store. Otherwise, since the store may have dropped the report
// as older than the one it holds, the report is read again as the store holds it now
// (Deps.ClaimActivity): only a stored report of that launch that says no background work runs
// goes on. Each recipient is then posted supervise.BackgroundHoldCleared, which its machine
// decides on its own feed, so the request decides nothing. With no recipient, or a stored report
// that says work runs, it logs nothing.
//
// The order closes the race with a decision that writes a hold while the report is stored: the
// route stores the report before this reads the published views and before it reads the store,
// and the machine publishes a new record before it reads the stored report again (supervise's
// refreshBackgroundHold), so a record published after this read the views is read against the
// stored report by its own machine. A read of the store that fails is logged, and leaves each
// record to the held claim's next decision.
func (s *supervisor) activityStored(ctx context.Context, holder claim.Token, generation uint64, received time.Time) {
	m, ok := s.supervisedMember(holder)
	if !ok || s.deps.ClaimActivity == nil {
		return
	}
	recipients := s.backgroundHoldRecipients(m.issue, holder, generation)
	if len(recipients) == 0 {
		return
	}
	report, held, err := s.deps.ClaimActivity(ctx, holder, generation)
	if err != nil {
		s.log.Warn("supervise: a stored activity report could not be read again; a background hold it may have ended waits for the held claim's next decision",
			"holder", holder, "generation", generation, "received", received, "error", err)
		return
	}
	if !held || report.Background {
		return
	}
	s.log.Info(backgroundHoldClearedLine,
		"holder", holder, "generation", generation, "received", received, "reported", report.At, "decide", recipients)
	for _, token := range recipients {
		s.post(token, supervise.BackgroundHoldCleared{Claim: token, Holder: holder, HolderGeneration: generation, ReceivedAt: received})
	}
}

// backgroundLaunchEnded is supervise's Deps.BackgroundLaunchEnded: holder's launch generation,
// which counted for the background read (claimBackgroundWork), stopped counting at an accepted
// publish of holder's machine, whatever caller's decision made it: a relaunch, a suspension, a
// failure, a retirement, a process found gone or a death charged, by the feed, the outbox, the
// pause, the boot, a wake or an operator. Each claim whose recorded hold that launch made
// (backgroundHoldRecipients) is put supervise.BackgroundHoldCleared on its inbox, to read its
// hold again; with no such claim it logs nothing.
//
// It runs inside that decision, with holder's machine locked (supervise's Machine.unlock), so it
// reads only what takes no lock — the snapshot of the machines, each one's published claim, and a
// member's load (supervised, supervisedMember) — and takes only each inbox's own lock
// (inbox.put). It takes neither s.mu nor another machine's lock, so it never calls post, which
// takes s.mu: OnDurableState and Create take a machine's lock while they hold s.mu, so a read
// lock taken here could wait behind a writer that waits on this machine. It decides nothing and
// reads nothing from the store; each recipient decides the event on its own feed. An inbox halt
// closed takes the event and hands it to no one, as the daemon's stop leaves every event.
func (s *supervisor) backgroundLaunchEnded(holder claim.Token, generation uint64) {
	m, ok := s.supervisedMember(holder)
	if !ok {
		return
	}
	recipients := s.backgroundHoldRecipients(m.issue, holder, generation)
	if len(recipients) == 0 {
		return
	}
	s.log.Info(backgroundLaunchEndedLine, "holder", holder, "generation", generation, "decide", recipients)
	for _, token := range recipients {
		if recipient, ok := s.supervisedMember(token); ok {
			recipient.inbox.put(supervise.BackgroundHoldCleared{Claim: token, Holder: holder, HolderGeneration: generation})
		}
	}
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
	for other, m := range s.everyMember {
		if other != token && m.issue == ended.issue {
			m.inbox.put(supervise.IssueTurnEnded{Claim: other})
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

// Create stores a new claim, queued, and supervises it. An explicit operator prompt is kept
// under the state directory as a test override; ordinary claims have no override and the specs
// composer supplies their role prompt parts. A claim the daemon already supervises is returned as
// it is.
func (s *supervisor) Create(ctx context.Context, c supervise.Claim, rolePrompt string) (*supervise.Machine, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if existing, ok := s.supervisedMember(c.Token); ok {
		return existing.machine, false, nil
	}
	if s.stopped {
		return nil, false, errors.New("the daemon is stopping")
	}
	if rolePrompt != "" {
		path := rolePromptPath(s.stateDir, c.Token)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, false, fmt.Errorf("keep the role prompt of %s: %w", c.Token, err)
		}
		if err := os.WriteFile(path, []byte(rolePrompt), 0o600); err != nil {
			return nil, false, fmt.Errorf("keep the role prompt of %s: %w", c.Token, err)
		}
	}
	bound, err := s.deps.Store.AdmitClaim(ctx, c)
	if err != nil {
		return nil, false, err
	}
	c = bound
	m, err := supervise.NewMachine(s.ctx, s.deps, c)
	if err != nil {
		return nil, false, err
	}
	s.add(c.Token, m)
	return m, true, nil
}

// EveryClaimOfProject is every claim of this daemon's project, as the store holds them, read in
// one statement (store.EveryClaimOfProject): the forwarder of the operator's list asked with no
// parameter, one of the three answers that may read every claim of the project. Every other
// reader reads the claims its answer names.
func (s *supervisor) EveryClaimOfProject(ctx context.Context) ([]supervise.Claim, error) {
	return s.store.EveryClaimOfProject(ctx, s.project)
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

// ClaimsPage is one page of this daemon's project's claims in byte order of their tokens
// (store.ClaimsPage).
func (s *supervisor) ClaimsPage(ctx context.Context, after claim.Token, limit int) ([]supervise.Claim, bool, error) {
	return s.store.ClaimsPage(ctx, s.project, after, limit)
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
//
// Once every claim has its machine, so the background read sees the whole of each issue
// (claimBackgroundWork), each restored claim whose pending task records a background hold is
// posted supervise.BackgroundHoldCleared naming the recorded holder and launch (readHoldsAgain).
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
	s.readHoldsAgain()
	return unfinished, nil
}

// readHoldsAgain posts each supervised claim whose published pending task records a background
// hold supervise.BackgroundHoldCleared, naming that record's holder and launch: the boot's one
// pass over the holds the previous daemon recorded (restore), which no later sweep repeats. The
// event's row reads each hold again, so a hold that ended while no daemon ran clears — its holder
// relaunched, left supervision or stopped counting, or its clearing report reached the store and a
// crash lost the post — and a hold that stands keeps its episode, whose notice is not asked again.
// It runs before the API serves, so the machines it reads are the ones restore built.
func (s *supervisor) readHoldsAgain() {
	for _, machine := range s.supervised() {
		c := machine.Published()
		if c.Pending == nil || c.Pending.BackgroundHold == nil {
			continue
		}
		hold := c.Pending.BackgroundHold
		s.post(c.Token, supervise.BackgroundHoldCleared{Claim: c.Token, Holder: hold.Holder, HolderGeneration: hold.HolderGeneration})
	}
}

// add supervises m, starting the goroutine that feeds it. The caller holds mu.
func (s *supervisor) add(token claim.Token, m *supervise.Machine) {
	m.OnDurableState(s.durableState)
	queue := newInbox()
	s.members.Store(token, &member{machine: m, inbox: queue, issue: m.Claim().Issue})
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
	go func() {
		ctx, cancel := context.WithTimeout(store.ForConcurrentWorker(s.supervisor.ctx), keepFinalBound)
		defer cancel()
		if err := store.Transact(ctx, s.supervisor.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			return record.NewStore().KeepFinal(ctx, tx, key, read, profile)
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

// supervisedMachine is the claim's machine, read without mu from members (supervisedMember),
// for the readers that must not wait on a Create: every read of a claim through the outbox's
// supervisedClaim, the engine's reads of a step's agent and of its agents' totals (stepAgent,
// readTotals), and the pump's read of a launch's profile (keepFinal). Create holds mu across the
// store's AdmitClaim, which waits on the fact lock (intake.SerializeFacts), so a reader holding
// that lock and waiting on mu would wait on a Create that waits on it, which nothing in
// PostgreSQL can see or break. A reader outside a fact's transaction would wait out the Create's
// store write. A claim whose Create has not added its machine yet is not found, as it was not
// found before that Create began.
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
			AgentInvoked: ev.AgentInvoked, Status: ev.Status, Error: ev.Error, Retryable: ev.Retryable,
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
