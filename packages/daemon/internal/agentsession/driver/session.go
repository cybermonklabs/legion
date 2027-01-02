package driver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const releaseBound = 5 * time.Second

type session struct {
	d     *Driver
	entry *entry
	id    uuid.UUID
	lease *lease
	head  sessionlog.Head
	// historySeq is the last observed history revision, or -1 before any read.
	historySeq int64
	// faultSeq locates the replay operation that was in progress on failure.
	faultSeq int64

	// From the agent definition. setupErr is why the session cannot call a model; each model
	// call then records it as the turn's failure. bound is the tools the session's row limits it
	// to (nil for none); base is the tools its authority allows; allowed is those it may call now:
	// the tools its window's head offers, and only the driver-placed ones while it has no
	// workspace.
	def              agentdef.Definition
	definitionLoaded bool // The definition was read and parsed, even if later setup failed.
	definitionStored bool // The active deployment definition exists in the content store.
	routes           []modelcall.Route
	reqHead          reqctx.Head
	setupErr         error
	bound            []string
	base             []string
	policyHead       *event.WindowHead
	allowed          []string
	depth            int
	workspace        *event.WorkspaceRef
	extensionHooks   []hooks.Spec
	extensionServers []mcpclient.ServerSpec
	clientServers    []mcpclient.ServerSpec
	inheritedHooks   []hooks.Spec
	extensionErr     error
	bundleSkills     []agentdef.Skill
	bundleAgents     []agentdef.Definition
	probeMCP         bool // Only set on an isolated replacement-window candidate.
	pendingWindow    *windowActivation

	state         core.State
	fed           int64
	window        reqctx.Window
	origin        snap
	since         []replayEvent
	facts         facts
	planned       map[core.CallID]event.ToolPlanned
	replyCalls    map[core.CallID]event.Item
	taskPositions map[core.CallID]taskPosition
	startedOn     map[core.CallID]string
	incarnations  map[string]uuid.UUID
	unregistered  map[string]bool
	terminal      map[int64]core.Fault
	queue         []core.Effect
	manual        manualCompaction
	hookHistory   hookHistory

	model          *modelRun
	modelDone      chan modelResult
	mcpDone        chan mcpCallResult
	mcpCalls       map[core.CallID]context.CancelFunc
	retried        core.CallModel
	stopping       bool
	turnWork       context.Context
	turnCancel     context.CancelFunc
	turnDeadline   time.Time
	deadlineQueued bool
	callID         string
	// fixedWarned is set once the driver has warned that the window's fixed part alone passes the
	// recovery band.
	fixedWarned bool
	// shrinkWarned is set once the driver has warned that no method of the order finds anything to
	// compact.
	shrinkWarned bool
	// scanned is the newest seq a catch-up read while a model call ran, which it fed nothing of:
	// the next such read starts after it.
	scanned int64
	// wrote is set once this lease committed an event, which flushLive may owe the live sink.
	wrote atomic.Bool
}

type taskPosition struct {
	planned, started int64
}

type snap struct {
	seq   int64
	state core.State
	facts facts
}

var errLeaseLost = errors.New("driver: the lease is lost")

// runSession takes sid's lease, rebuilds the session and drives it until it has no work left, then
// releases the lease. Another driver's live lease, or no such session, is nothing to do. On an
// error the lease is released too, once any session fault is recorded, so another driver can take
// the session at once (one of a later release, say, for a checkpoint this one cannot read). The
// release notifies no driver, so a failed session does not loop: a new notice, or Wake's next
// sweep at most a lease later, yields it again. A panic in the session's work stays its own.
func (d *Driver) runSession(ctx context.Context, sid uuid.UUID, e *entry) (err error) {
	defer catchSessionPanic(&err)
	taken, at, held, err := d.take(ctx, sid)
	if err != nil {
		if errors.Is(err, sessionlog.ErrHeld) || errors.Is(err, sessionlog.ErrNoSession) || ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("acquire: %w", err)
	}
	epoch := taken.Epoch
	l := d.hold(ctx, sid, taken, at, held)
	defer l.end()
	s := &session{
		d: d, entry: e, id: sid, lease: l, historySeq: -1,
		planned:    map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{},
		startedOn:  map[core.CallID]string{},
		terminal:   map[int64]core.Fault{},
		modelDone:  make(chan modelResult, 1),
	}
	err = s.runHeld(ctx)
	// Cancel any model work before recording a fault or releasing the lease.
	l.stop()
	switch {
	case errors.Is(err, errLeaseLost), s.isLost(err):
		if !l.markStored() {
			d.forget(ctx, sid, epoch)
		}
		return nil
	case ctx.Err() != nil:
		err = nil // An orderly shutdown releases the lease without charging a fault.
	}
	bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseBound)
	defer cancel()
	if errors.Is(err, event.ErrUnsupportedLayout) {
		d.cfg.Logger.Warn("driver: session needs a driver that reads its event layout", "session", sid, "error", err)
		if rel := d.cfg.Log.ReleaseUnreadable(bound, sid, epoch, err.Error()); rel != nil && !errors.Is(rel, sessionlog.ErrFenced) {
			return fmt.Errorf("release to a reader of a later layout: %w", rel)
		}
		return nil
	}
	if err != nil {
		var p *sessionPanic
		isPanic := errors.As(err, &p)
		if isPanic {
			d.cfg.Logger.Error("driver: recovered a session panic", "session", sid, "error", p, "stack", string(p.stack))
		}
		if !l.isLost() && s.historySeq >= 0 && (isPanic || errors.Is(err, sessionlog.ErrHistory)) {
			if fault := d.cfg.Log.RecordSessionFault(bound, sid, epoch, s.historySeq, s.faultSeq, !isPanic, err.Error()); fault != nil {
				return errors.Join(err, fmt.Errorf("record session fault: %w", fault))
			}
			head, check := d.cfg.Log.Head(bound, sid)
			if check != nil {
				return errors.Join(err, fmt.Errorf("read session after recording fault: %w", check))
			}
			if head.QuarantineReason != "" {
				if stop := d.stopToolScopes(bound, sid, epoch); stop != nil {
					return errors.Join(err, stop)
				}
			}
		}
	}
	if !l.isLost() {
		if rel := d.cfg.Log.Release(bound, sid, epoch); rel != nil && !errors.Is(rel, sessionlog.ErrFenced) {
			return errors.Join(err, fmt.Errorf("release: %w", rel))
		}
	}
	return err
}

// take acquires sid's lease within the driver's admission. It takes the exclusive slot when the
// driver holds no other unmarked lease, so the session may be a suspect; otherwise it takes a
// shared slot and, if the log refuses the session as a suspect, waits for the exclusive slot and
// tries again. A suspect waiting so holds no lease, so a death of this process cannot charge it.
// at is when the Acquire that took the lease was sent: the database runs the lease from when its
// statement ran, at or after then.
func (d *Driver) take(ctx context.Context, sid uuid.UUID) (taken sessionlog.Taken, at time.Time, held slot, err error) {
	if held, err = d.admit.enterAlone(ctx); err != nil {
		return taken, at, noSlot, err
	}
	at = d.cfg.Clock.Now()
	taken, err = d.cfg.Log.AcquireLease(ctx, sid, d.cfg.Owner, held == exclusive)
	if errors.Is(err, sessionlog.ErrSuspect) {
		d.admit.leave(held)
		if held, err = exclusive, d.admit.enter(ctx, exclusive); err != nil {
			return taken, at, noSlot, err
		}
		at = d.cfg.Clock.Now()
		taken, err = d.cfg.Log.AcquireLease(ctx, sid, d.cfg.Owner, true)
	}
	switch {
	case err != nil:
		d.admit.leave(held)
		return taken, at, noSlot, err
	case held == exclusive && !taken.Suspect:
		d.admit.share()
		held = shared
	}
	return taken, at, held, nil
}

// forget tells the log that this live driver lost the lease of epoch before the log stored its
// mark, every Renew until the log answers, or once more after ctx ends: no process died, so the
// lease charges nobody.
func (d *Driver) forget(ctx context.Context, sid uuid.UUID, epoch int64) {
	for {
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseBound)
		err := d.cfg.Log.ForgetLostLease(bound, sid, epoch)
		cancel()
		if err == nil || errors.Is(err, sessionlog.ErrNoSession) || ctx.Err() != nil {
			return
		}
		d.cfg.Logger.Warn("driver: could not tell the log a lost lease was no death; trying again", "session", sid, "epoch", epoch, "error", err)
		timer := d.cfg.Clock.NewTimer(d.cfg.Renew)
		select {
		case <-timer.C():
		case <-ctx.Done():
			timer.Stop()
			return
		}
	}
}

// runHeld serves the session under its lease. run is the driver's context: the sessions a smaller
// reservation lets in start under it, not under this lease.
func (s *session) runHeld(run context.Context) (err error) {
	defer catchSessionPanic(&err)
	defer func() {
		bound, cancel := context.WithTimeout(context.WithoutCancel(s.ctx()), releaseBound)
		defer cancel()
		if errors.Is(err, errLeaseLost) || s.isLost(err) {
			s.loseLease()
		}
		s.flushLive(bound)
	}()
	defer s.clearTurnDeadline()
	if err := s.resume(); err != nil {
		return err
	}
	d, e, l := s.d, s.entry, s.lease
	// The session's routes and window are known now: hold only what they need.
	need := s.reservation()
	d.mu.Lock()
	d.reserveLocked(run, e, need)
	d.mu.Unlock()
	for {
		if err := s.drain(); err != nil {
			return err
		}
		if s.state.Lost {
			return errLeaseLost
		}
		if s.idle() {
			if d.leave(e, s.fed) {
				return nil
			}
			if err := s.catchUp(); err != nil {
				return err
			}
			continue
		}
		if s.model == nil {
			if err := l.mark(s.ctx()); err != nil {
				return err
			}
		}
		select {
		case <-s.ctx().Done():
			if l.isLost() {
				return errLeaseLost
			}
			return nil
		case <-l.lost:
			return errLeaseLost
		case <-l.renewed:
			if err := s.checkIncarnations(); err != nil {
				return err
			}
		case <-s.turnDeadlineDone():
			s.stopAtTurnDeadline()
		case <-s.entry.kick:
			if !d.wants(s.entry, s.fed) {
				continue
			}
			if err := s.catchUp(); err != nil {
				return err
			}
		case r := <-s.mcpDone:
			if err := s.finishMCP(r); err != nil {
				return err
			}
		case r := <-s.modelDone:
			if err := s.modelFinished(r); err != nil {
				return err
			}
		}
	}
}

func (s *session) ctx() context.Context { return s.lease.ctx }

func (s *session) log() sessionlog.Log { return s.d.cfg.Log }

func (s *session) isLost(err error) bool {
	return errors.Is(err, sessionlog.ErrFenced) || errors.Is(err, executor.ErrStale) ||
		(s.lease.isLost() && errors.Is(err, context.Canceled))
}

func (s *session) loseLease() {
	s.apply(core.LeaseLost{})
	s.queue = nil
	s.lease.lose()
}

func (s *session) resume() error {
	loaded, err := s.load()
	if err != nil {
		return err
	}
	if loaded.Head.WorktreePending && !loaded.Head.ClosePending && loaded.Head.State != sessionlog.StateEnded {
		if err := s.resolveForkWorkspace(loaded.Head, loaded.Checkpoint); err != nil {
			return err
		}
		// Replay the committed workspace or racing close along with the rest of the tail.
		loaded, err = s.load()
		if err != nil {
			return err
		}
	}
	s.head = loaded.Head
	s.workspace = loaded.Head.Spec.Workspace
	if err := s.restoreReplay(loaded); err != nil {
		return historyFault(err)
	}
	if err := s.loadMCPServers(); err != nil {
		return err
	}
	if err := s.loadInheritedHooks(loaded); err != nil {
		return historyFault(err)
	}
	if err := s.restoreManualCompaction(); err != nil {
		return err
	}
	s.setup()
	if err := s.replay(loaded); err != nil {
		return historyFault(err)
	}
	s.syncTurnDeadline()
	// Replay discards effects; Recovered decides whether a cancel is still owed.
	s.stopping = false
	rec, err := s.reconcile()
	if err != nil {
		return err
	}
	s.step(core.Recovered{Live: callIDs(rec.Live), Exited: callIDs(rec.Exited), Missing: callIDs(rec.Missing)})
	if loaded.Checkpoint != nil {
		if err := s.resumeRewindCloses(); err != nil {
			return err
		}
	}
	if s.fed < s.hookHistory.writtenThrough {
		if err := s.catchUp(); err != nil {
			return err
		}
	}
	if err := s.openWindow(); err != nil {
		return err
	}
	s.stopAtCostLimit()
	if s.head.State == sessionlog.StateEnded {
		// A holder may have died after committing the end, before either cleanup.
		if err := s.stopToolScopes(); err != nil {
			return err
		}
		return s.closeChildren()
	}
	if s.manual.seq != 0 {
		return s.catchUp()
	}
	return nil
}

func (s *session) load() (sessionlog.Snapshot, error) {
	loaded, err := s.log().Load(s.ctx(), s.id)
	if loaded.Head.ID == s.id {
		s.historySeq = loaded.Head.HeadSeq
		s.faultSeq = loaded.Head.CheckpointSeq
	}
	if err != nil {
		return loaded, fmt.Errorf("load: %w", err)
	}
	return loaded, nil
}

// restoreReplay decodes the committed window before setup reads its policy.
func (s *session) restoreReplay(loaded sessionlog.Snapshot) error {
	for _, group := range [...][]event.Event{loaded.Tail, loaded.Inputs, loaded.Calls} {
		for _, ev := range group {
			if err := ev.CheckLayout(); err != nil {
				return err
			}
		}
	}
	var err error
	var floor int64
	var baseFacts facts
	if loaded.Checkpoint != nil {
		s.faultSeq = loaded.Checkpoint.Seq
		s.hookHistory.checkpoint = loaded.Checkpoint.Seq
		if err := loaded.Checkpoint.CheckLayout(); err != nil {
			return err
		}
		cp, err := event.Decode[event.Checkpoint](loaded.Checkpoint.Body)
		if err != nil {
			return fmt.Errorf("checkpoint seq %d: %w", loaded.Checkpoint.Seq, err)
		}
		if cp.CoreStateVersion > core.StateVersion {
			return fmt.Errorf("%w: checkpoint seq %d holds core_state layout %d, newer than this release reads (%d)",
				event.ErrUnsupportedLayout, loaded.Checkpoint.Seq, cp.CoreStateVersion, core.StateVersion)
		}
		if s.state, err = core.Init(cp.CoreStateVersion, cp.CoreState); err != nil {
			return fmt.Errorf("checkpoint seq %d: %w", loaded.Checkpoint.Seq, err)
		}
		floor = cp.CoversToSeq
		baseFacts = factsOf(cp, s.state)
		if retry := cp.OverflowRetry; retry != nil {
			s.retried = core.CallModel{Turn: retry.Turn, Step: retry.Step}
		}
	} else {
		parent := ""
		if s.head.Spec.Parent != nil {
			parent = s.head.Spec.Parent.String()
		}
		s.state = core.State{}
		s.apply(core.Opened{Parent: parent, OneTurn: s.head.Spec.OneTurn})
	}
	if s.window, err = reqctx.Resume(loaded.Checkpoint, loaded.Tail); err != nil {
		return err
	}
	if err := s.window.LoadCheckpointRaw(s.ctx(), s.log()); err != nil {
		return err
	}
	if err := s.window.LoadFrames(s.ctx(), s.log()); err != nil {
		return err
	}
	baseFacts.child = s.head.Spec.Parent != nil
	s.fed = floor
	s.origin, s.facts = snap{seq: floor, state: s.state, facts: baseFacts}, baseFacts
	// The live state reuses its call array; the window's replay base keeps its own.
	s.state.Calls = slices.Clone(s.state.Calls)
	return nil
}

// replay feeds the tail without executing core effects. It repairs a missing hook fact before
// the core reads the triggering event, but never reruns a hook from earlier window authority.
func (s *session) replay(loaded sessionlog.Snapshot) error {
	for _, ev := range slices.Concat(loaded.Calls, loaded.Tail) {
		s.index(ev)
	}
	s.refreshAllowed()
	s.terminal = terminalReplies(loaded.Tail)
	var reconciled bool
	var frontier int64
	if len(s.extensionHooks) != 0 {
		frontier = hookReplayFrontier(loaded.Tail)
		for _, ev := range slices.Backward(loaded.Tail) {
			if ev.Seq < frontier {
				break
			}
			if ev.Kind != event.KindCheckpoint {
				continue
			}
			var cp struct {
				Method     event.Method            `json:"method"`
				Definition *event.WindowDefinition `json:"definition"`
			}
			if err := json.Unmarshal(ev.Body, &cp); err != nil {
				return err
			}
			if cp.Definition != nil && cp.Method != event.MethodOpen {
				frontier = ev.Seq
				break
			}
		}
	}
	for _, ev := range loaded.Tail {
		if s.d.hooks.beforeFeed != nil && ev.Seq >= frontier {
			p, matched, err := s.feedHookPoint(ev)
			if err != nil {
				return err
			}
			if s.missingHookFacts(p, matched) {
				if !reconciled {
					if _, err := s.reconcile(); err != nil {
						return err
					}
					reconciled = true
				}
				if err := s.finishFeedHooks(p, matched); err != nil {
					return err
				}
			}
		}
		if err := s.feed(ev, false, true); err != nil {
			return err
		}
	}
	return nil
}

// reconcile reads unfinished calls under the new lease. A failed request is not evidence
// that a started call is missing: leave it open and ask again on renewal. Acquiring the
// lease already fences a late start from a prior epoch.
func (s *session) reconcile() (executor.Reconciliation, error) {
	byExecutor := map[string][]string{}
	if s.workspace != nil {
		byExecutor[s.workspace.ExecutorID] = []string{}
	}
	var out executor.Reconciliation
	ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), DefaultExecutorCallTimeout)
	defer cancel()
	for _, c := range s.state.Calls {
		if c.Status == core.Planning || c.Status == core.Done {
			continue
		}
		if c.Placement == core.PlaceDriver {
			if c.Status == core.Started {
				out.Missing = append(out.Missing, string(c.ID))
			}
			continue
		}
		id, ok := s.startedOn[c.ID]
		if !ok {
			if s.workspace == nil {
				continue
			}
			id = s.workspace.ExecutorID
		}
		byExecutor[id] = append(byExecutor[id], string(c.ID))
	}
	var seen map[string]uuid.UUID
	if len(byExecutor) != 0 {
		var err error
		seen, err = s.log().ExecutorIncarnations(ctx, slices.Collect(maps.Keys(byExecutor)))
		if err != nil {
			return out, err
		}
	}
	for id, calls := range byExecutor {
		rec, err := s.reconcileWith(ctx, id, calls)
		if s.isLost(err) || s.ctx().Err() != nil {
			return out, err
		}
		if err != nil {
			s.d.cfg.Logger.Warn("driver: acquire could not reconcile executor; started calls will be checked on renewal",
				"session", s.id, "executor", id, "error", err)
			for _, call := range calls {
				if s.callStatus(core.CallID(call)) == core.Started {
					out.Live = append(out.Live, call)
				}
			}
			continue
		}
		s.recordIncarnation(id, seen)
		out.Live = append(out.Live, rec.Live...)
		out.Exited = append(out.Exited, rec.Exited...)
		out.Missing = append(out.Missing, rec.Missing...)
	}
	return out, nil
}

// reconcileOnce bounds a registry lookup and command together, for callers outside acquire.
func (s *session) reconcileOnce(id string, calls []string) (executor.Reconciliation, error) {
	ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), DefaultExecutorCallTimeout)
	defer cancel()
	return s.reconcileWith(ctx, id, calls)
}

func (s *session) reconcileWith(ctx context.Context, id string, calls []string) (executor.Reconciliation, error) {
	ex, err := s.d.cfg.CurrentExecutor(ctx, id)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return executor.Reconciliation{Missing: calls}, nil
	}
	if err != nil {
		return executor.Reconciliation{}, err
	}
	result, err := ex.Reconcile(ctx, executor.Reconcile{Session: s.id, Epoch: s.lease.epoch, Calls: calls})
	if errors.Is(err, executor.ErrRecordDirLost) {
		return executor.Reconciliation{Missing: calls}, nil
	}
	return result, err
}

func (s *session) apply(e core.Event) []core.Effect {
	var effects []core.Effect
	if observe := s.d.cfg.Stepped; observe != nil {
		observe(s.id, s.state, e)
		s.state, effects = core.Step(s.state, e)
	} else {
		effects = core.StepOwned(&s.state, e)
	}
	if _, ok := e.(core.CancelApplied); ok {
		s.stopping = false
	}
	for _, eff := range effects {
		if _, ok := eff.(core.ApplyCancel); ok {
			s.stopping = true
		}
	}
	return effects
}

func (s *session) step(e core.Event) {
	s.queue = append(s.queue, s.apply(e)...)
}

func (s *session) feed(ev event.Event, act, inWindow bool) error {
	if ev.Seq <= s.fed {
		return nil
	}
	s.faultSeq = ev.Seq
	if err := ev.CheckLayout(); err != nil {
		return err
	}
	if act && s.d.hooks.beforeFeed != nil {
		if err := s.d.hooks.beforeFeed(s, ev); err != nil {
			return err
		}
	}
	s.fed = ev.Seq
	if s.liveOwn(ev) {
		s.d.live.Committed(ev)
	}
	if !inWindow {
		switch ev.Kind {
		case event.KindCheckpoint:
			if err := s.window.Rebase(ev); err != nil {
				return fmt.Errorf("checkpoint seq %d: %w", ev.Seq, err)
			}
			s.activateWindow(ev.Seq)
			s.hookHistory.checkpoint = ev.Seq
			if err := s.window.LoadCheckpointRaw(s.ctx(), s.log()); err != nil {
				return err
			}
			if err := s.window.LoadFrames(s.ctx(), s.log()); err != nil {
				return err
			}
			s.refreshAllowed()
		case event.KindWorkspaceSet:
			set, err := event.Decode[event.WorkspaceSet](ev.Body)
			if err != nil {
				return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
			}
			s.workspace = set.Workspace
			s.extensionErr = s.resolveExtensions()
			s.refreshAllowed()
			s.window.Append(ev)
		default:
			s.window.Append(ev)
		}
		s.grow()
	}
	s.index(ev)
	replay := s.decoded(ev)
	ce, err := s.translate(replay, s.facts.turn.Refusal)
	if err != nil {
		return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
	}
	if err := s.observeManualCompaction(ev, act); err != nil {
		return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
	}
	if ce != nil {
		effects := s.apply(ce)
		if act {
			s.queue = append(s.queue, effects...)
		}
	}
	// Replaying an input for a checkpoint reads the wake flag only. Neither
	// its text nor its persisted JSON belongs in the replay slice.
	if in, ok := ce.(core.Input); ok {
		replay.Event.Body = nil
		replay.wake = in.Wake
	}
	s.since = append(s.since, replay)
	s.facts = s.facts.add(replay, s.planned)
	switch ce.(type) {
	case core.TurnStarted:
		if act && s.facts.turn.BudgetBlocked {
			s.stopAtCostLimit()
		}
	case core.Reply, core.Checkpoint:
		if act {
			s.stopAtCostLimit()
		}
	}
	switch cp := ce.(type) {
	case core.Checkpoint:
		s.rebase(cp.CoversTo)
		s.forget(cp.CoversTo)
	case core.Rewound:
		s.rebase(cp.CoversTo)
		s.forget(cp.CoversTo)
	}
	return nil
}

func (s *session) stopAtCostLimit() {
	t := s.facts.turn
	if !s.stopping && s.state.Phase == core.Running && s.state.Cancel == core.CancelNone &&
		int64(t.Turn) == s.state.Turn && (t.BudgetBlocked || s.d.cfg.CostLimit > 0 && t.Usage.CostUSD >= s.d.cfg.CostLimit) {
		s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
	}
}

func (s *session) liveOwn(ev event.Event) bool {
	return ev.Author == event.AuthorDriver && ev.Epoch == s.lease.epoch && ev.Kind != event.KindModelReply
}

func (s *session) flushLive(ctx context.Context) {
	if !s.wrote.Load() {
		return
	}
	evs, err := s.log().Range(ctx, s.id, s.fed+1, math.MaxInt64)
	if err != nil {
		s.d.cfg.Logger.Warn("driver: the live sink may lack events this lease wrote", "session", s.id, "after_seq", s.fed, "error", err)
		return
	}
	for _, ev := range evs {
		if s.liveOwn(ev) {
			s.d.live.Committed(ev)
		}
	}
}

func (s *session) index(ev event.Event) {
	if s.d.hooks.index != nil {
		s.d.hooks.index(s, ev)
	}
	switch ev.Kind {
	case event.KindToolPlanned:
		if p, err := event.Decode[event.ToolPlanned](ev.Body); err == nil {
			s.planned[core.CallID(p.CallID)] = p
			if p.Name == tools.Task {
				if s.taskPositions == nil {
					s.taskPositions = make(map[core.CallID]taskPosition)
				}
				pos := s.taskPositions[core.CallID(p.CallID)]
				pos.planned = ev.Seq
				s.taskPositions[core.CallID(p.CallID)] = pos
			}
		}
	case event.KindToolStarted:
		if st, err := event.Decode[event.ToolStarted](ev.Body); err == nil {
			s.startedOn[core.CallID(st.CallID)] = st.ExecutorID
			if pos, ok := s.taskPositions[core.CallID(st.CallID)]; ok {
				pos.started = ev.Seq
				s.taskPositions[core.CallID(st.CallID)] = pos
			}
		}
	}
}

// replayEvent is a fed event as the session keeps it to replay at a checkpoint: an input's wake
// flag only, and a model reply or tool result as its decoded body, which the window shares, without
// the log's raw bytes.
type replayEvent struct {
	event.Event
	wake   bool
	reply  *event.ModelReply
	result *event.ToolResult
}

// decoded is ev to translate, fold and replay: a model reply or tool result decoded once, by the
// window, which holds ev unless it is a checkpoint. Where ev's body does not decode, it keeps it,
// so translate reports the error as before.
func (s *session) decoded(ev event.Event) replayEvent {
	out := replayEvent{Event: ev}
	switch ev.Kind {
	case event.KindModelReply:
		if r, err := s.window.Reply(ev); err == nil {
			out.reply, out.Body = &r, nil
		}
	case event.KindToolResult:
		if r, err := s.window.Result(ev); err == nil {
			out.result, out.Body = &r, nil
		}
	}
	return out
}

func (e replayEvent) modelReply() (event.ModelReply, error) {
	if e.reply != nil {
		return *e.reply, nil
	}
	return event.Decode[event.ModelReply](e.Body)
}

func (e replayEvent) toolResult() (event.ToolResult, error) {
	if e.result != nil {
		return *e.result, nil
	}
	return event.Decode[event.ToolResult](e.Body)
}

func (s *session) at(seq int64) (core.State, facts) {
	st, f := s.origin.state, s.origin.facts
	for _, ev := range s.since {
		if ev.Seq > seq {
			break
		}
		if ev.Kind == event.KindInput {
			st, _ = core.Step(st, core.Input{Seq: ev.Seq, Wake: ev.wake})
			continue
		}
		if ce, err := s.translate(ev, f.turn.Refusal); err == nil && ce != nil {
			st, _ = core.Step(st, ce)
		}
		f = f.add(ev, s.planned)
	}
	return st, f
}

func (s *session) rebase(coversTo int64) {
	if coversTo <= s.origin.seq {
		return
	}
	st, f := s.at(coversTo)
	s.origin = snap{seq: coversTo, state: st, facts: f}
	i := slices.IndexFunc(s.since, func(ev replayEvent) bool { return ev.Seq > coversTo })
	if i < 0 {
		i = len(s.since)
	}
	s.since = slices.Clone(s.since[i:])
	s.hookHistory.compact(coversTo, int(st.Turn))
}

// forget drops what the session keeps of each call the core let go at a checkpoint, which covered
// its reply and its result, and of each failed reply the checkpoint covered: no later event names
// them. So these maps hold the window's calls, not every call of a lease held for long.
func (s *session) forget(coversTo int64) {
	held := make(map[core.CallID]bool, len(s.state.Calls))
	for _, c := range s.state.Calls {
		held[c.ID] = true
	}
	maps.DeleteFunc(s.planned, func(id core.CallID, _ event.ToolPlanned) bool { return !held[id] })
	maps.DeleteFunc(s.replyCalls, func(id core.CallID, _ event.Item) bool { return !held[id] })
	maps.DeleteFunc(s.startedOn, func(id core.CallID, _ string) bool { return !held[id] })
	maps.DeleteFunc(s.taskPositions, func(id core.CallID, _ taskPosition) bool { return !held[id] })
	maps.DeleteFunc(s.terminal, func(seq int64, _ core.Fault) bool { return seq <= coversTo })
}

func (s *session) catchUp() error {
	for {
		from := s.fed
		if s.model != nil {
			from = max(from, s.scanned)
		}
		evs, err := s.log().Range(s.ctx(), s.id, from+1, math.MaxInt64)
		if err != nil {
			return fmt.Errorf("read the log after seq %d: %w", from, err)
		}
		if len(evs) != 0 {
			s.historySeq = evs[len(evs)-1].Seq
		}
		if s.model != nil {
			for _, ev := range evs {
				if err := ev.CheckLayout(); err != nil {
					return historyFault(err)
				}
				s.scanned = ev.Seq
				switch ev.Kind {
				case event.KindCancelRequested, event.KindCloseRequested, event.KindRewindRequested:
					s.model.stop()
				}
			}
			return nil
		}
		for _, ev := range evs {
			if err := s.feed(ev, true, false); err != nil {
				return historyFault(err)
			}
		}
		if s.fed >= s.hookHistory.writtenThrough {
			return nil
		}
		if len(evs) == 0 {
			return fmt.Errorf("hook outcomes committed through %d but the log stopped at %d", s.hookHistory.writtenThrough, s.fed)
		}
	}
}

func historyFault(err error) error {
	if errors.Is(err, event.ErrUnsupportedLayout) {
		return err
	}
	return fmt.Errorf("%w: %w", sessionlog.ErrHistory, err)
}

// drain carries out the queued effects in order, stopping at the first that fails. A model call
// or compaction waits in the queue while the other runs beside the loop.
func (s *session) drain() error {
	for !s.state.Lost {
		s.syncTurnDeadline()
		s.stopAtTurnDeadline()
		var eff core.Effect
		if len(s.queue) > 0 {
			eff = s.queue[0]
		}
		_, ending := eff.(core.EndSession)
		call, calling := eff.(core.CallModel)
		// A provider overflow owns the configured repair and one retry. A pending
		// manual request can run before the next ordinary call or before closing.
		if (eff == nil || calling && call != s.retried || ending) && s.manual.seq != 0 && s.model == nil && !s.state.Compacting {
			handled, err := s.startManualCompaction()
			if err != nil {
				return err
			}
			if handled {
				continue
			}
		}
		if eff == nil || s.model != nil && (runsBeside(eff) || ending) {
			return nil
		}
		s.queue = s.queue[1:]
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

// runsBeside identifies effects that start a model call or compaction beside the session loop.
func runsBeside(eff core.Effect) bool {
	switch eff.(type) {
	case core.CallModel, core.Compact:
		return true
	}
	return false
}

// idle says whether the session has nothing to do until a new event: no turn, no call, no
// compaction or end on its way, and no model call running. A waiting input is work only while the
// session is open: a closing or ended session starts no turn, and the log keeps the input.
func (s *session) idle() bool {
	st := s.state
	waits := st.Session == core.SessionOpen && len(st.Waiting) > 0
	if s.model != nil || len(s.queue) > 0 || st.Phase != core.Idle || waits || st.Compacting || s.manual.seq != 0 {
		return false
	}
	if st.Session == core.SessionEnding || st.Session == core.SessionPublishing || st.Session == core.SessionClosing {
		return false
	}
	for _, c := range st.Calls {
		if c.Status != core.Done {
			return false
		}
	}
	return true
}

func callIDs(ids []string) []core.CallID {
	out := make([]core.CallID, len(ids))
	for i, id := range ids {
		out[i] = core.CallID(id)
	}
	return out
}
