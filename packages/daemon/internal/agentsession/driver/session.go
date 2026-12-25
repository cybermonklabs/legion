package driver

import (
	"context"
	"crypto/sha256"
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
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// releaseBound bounds the Release a leaving session sends, also when the driver shuts down.
const releaseBound = 5 * time.Second

// session is one session this driver holds the lease of: the core's State and what the driver
// needs to carry out its effects, rebuilt from the log on each acquire and dropped on release.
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

	// The window's durable definition. setupErr is recorded if a model cannot be called.
	// bound is the session row's authority limit; base is the authority of this window.
	def        agentdef.Definition
	routes     []modelcall.Route
	reqHead    reqctx.Head
	setupErr   error
	bound      []string
	base       []string
	policyHead *event.WindowHead
	depth      int
	workspace  *event.WorkspaceRef

	state core.State
	// fed is the newest seq the driver has fed to Step, or read up to.
	fed    int64
	window reqctx.Window
	// origin is the core state and the facts as of the window's floor, its checkpoint's
	// covers_to_seq, and since is every event fed after it: the state and facts at a later seq,
	// which the next checkpoint carries, are folded again from them.
	origin snap
	since  []replayEvent
	// facts are the sums as of the newest event fed.
	facts facts
	// planned is each call's tool_planned body; replyCalls each call's function_call item;
	// startedOn the executor that started each call.
	planned      map[core.CallID]event.ToolPlanned
	replyCalls   map[core.CallID]event.Item
	startedOn    map[core.CallID]string
	incarnations map[string]uuid.UUID
	unregistered map[string]bool
	// terminal is each failed model_reply that ends its turn, with the turn's fault: a failed
	// attempt that another model followed is in the log but ends nothing.
	terminal map[int64]core.Fault
	queue    []core.Effect

	model     *modelRun
	modelDone chan modelResult
	// retried is the step called again after no route could hold its request; stopping is set
	// while the driver owes a cancel_applied the core has not read yet.
	retried  core.CallModel
	stopping bool
	// callID is the call a driver-side tool runs for, while it runs.
	callID string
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

type snap struct {
	seq   int64
	state core.State
	facts facts
}

// errLeaseLost ends a session's loop whose lease is gone.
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
			// A notice names work this loop has not read, or asks for a recovery read.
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
		case <-s.entry.kick:
			if !d.wants(s.entry, s.fed) {
				continue
			}
			if err := s.catchUp(); err != nil {
				return err
			}
		case r := <-s.modelDone:
			if err := s.modelFinished(r); err != nil {
				return err
			}
		}
	}
}

// ctx is the lease's context: it ends when the lease is lost or let go.
func (s *session) ctx() context.Context { return s.lease.ctx }

func (s *session) log() sessionlog.Log { return s.d.cfg.Log }

// isLost says whether err means the lease is gone: the log refused a fenced write, the executor
// has seen a newer epoch, or the lease's context ended because the lease was lost.
func (s *session) isLost(err error) bool {
	return errors.Is(err, sessionlog.ErrFenced) || errors.Is(err, executor.ErrStale) ||
		(s.lease.isLost() && errors.Is(err, context.Canceled))
}

// loseLease tells Step the lease is gone and stops everything under it.
func (s *session) loseLease() {
	s.apply(core.LeaseLost{})
	s.queue = nil
	s.lease.lose()
}

// resume rebuilds the session from its newest checkpoint and the events after it, feeding them
// with their effects discarded, since each was carried out by an earlier holder or is still owed.
// It then asks the executor where the unfinished calls stand, before it writes anything, and feeds
// the answer as Recovered, whose effects are what is owed.
func (s *session) resume() error {
	loaded, err := s.log().Load(s.ctx(), s.id)
	if loaded.Head.ID == s.id {
		s.historySeq = loaded.Head.HeadSeq
		s.faultSeq = loaded.Head.CheckpointSeq
	}
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	s.head = loaded.Head
	s.workspace = loaded.Head.Spec.Workspace
	if err := s.restoreReplay(loaded); err != nil {
		return historyFault(err)
	}
	s.setup()
	if err := s.replay(loaded); err != nil {
		return historyFault(err)
	}
	rec, err := s.reconcile()
	if err != nil {
		return err
	}
	s.step(core.Recovered{Live: callIDs(rec.Live), Exited: callIDs(rec.Exited), Missing: callIDs(rec.Missing)})
	if loaded.Checkpoint == nil {
		// This is the first decision: the checkpoint that opens the first window.
		open, err := reqctx.Open(s.newWindowHead(), core.EncodeState(s.origin.state))
		if err != nil {
			return err
		}
		if err := s.writeEvent(open); err != nil {
			return err
		}
	}
	s.stopAtCostLimit()
	if s.head.State == sessionlog.StateEnded {
		// A holder may have died before sending the children's close requests.
		return s.closeChildren()
	}
	return nil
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
	} else {
		parent := ""
		if s.head.Spec.Parent != nil {
			parent = s.head.Spec.Parent.String()
		}
		s.state = core.State{}
		s.apply(core.Opened{Parent: parent})
	}
	if s.window, err = reqctx.Resume(loaded.Checkpoint, loaded.Tail); err != nil {
		return err
	}
	baseFacts.child = s.head.Spec.Parent != nil
	s.fed = floor
	s.origin, s.facts = snap{seq: floor, state: s.state, facts: baseFacts}, baseFacts
	// The live state reuses its call array; the window's replay base keeps its own.
	s.state.Calls = slices.Clone(s.state.Calls)
	return nil
}

// replay feeds the tail in order without running any of its effects.
func (s *session) replay(loaded sessionlog.Snapshot) error {
	// Every plan of the tail is read first, so a reply fed before its calls' plans takes the
	// placement they were planned with.
	for _, ev := range slices.Concat(loaded.Calls, loaded.Tail) {
		s.index(ev)
	}
	s.refreshAllowed()
	s.terminal = terminalReplies(loaded.Tail)
	for _, ev := range loaded.Tail {
		if err := s.feed(ev, false, true); err != nil {
			return err
		}
	}
	return nil
}

// setup reads the session's agent definition: its routes, the head of its requests, its tools and
// its recursion limit. A child holds exactly the tools its row lists, within its definition's; a
// root is bounded by its row's list only when it holds one. A root whose row holds no recursion
// limit takes the driver's.
func (s *session) setup() {
	spec := s.head.Spec
	if spec.Parent != nil || len(spec.Tools) > 0 {
		s.bound = append([]string{}, spec.Tools...)
	}
	s.depth = spec.Depth
	if spec.Parent == nil && s.depth == 0 {
		s.depth = s.d.cfg.Depth
	}
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil && len(cp.WindowHead.Models) != 0 {
		// Restore the running window from the committed definition, not from mutable files.
		return
	}
	def, err := s.definition(spec.Agent, spec.AgentDigest)
	if err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		s.def = agentdef.Definition{Compaction: slices.Clone(agentdef.DefaultCompaction)}
		s.base = s.d.tools.Allowed([]string{}, s.bound)
		return
	}
	s.def = def
	s.base = s.d.tools.Allowed(def.Tools, s.bound)
	s.reqHead = reqctx.Head{Role: def.Prompt, Rules: s.d.cfg.Rules}
	if s.reqHead.Skills, err = agentdef.LoadSkills(s.d.cfg.SkillDirs, def.Skills); err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		return
	}
	if s.routes, err = modelcall.Routes(s.d.cfg.Deployment, def); err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		return
	}
	if len(s.routes) == 0 {
		s.setupErr = fmt.Errorf("agent %q resolves to no model", spec.Agent)
	}
}

// definition is the agent definition the log stores under digest, or, with no digest, the one
// the driver's definitions hold under name.
func (s *session) definition(name, digest string) (agentdef.Definition, error) {
	var body []byte
	var path string
	var err error
	if digest != "" {
		_, body, err = s.log().AgentDefinition(s.ctx(), digest)
	} else {
		body, path, err = s.d.cfg.Agents(name)
	}
	if err != nil {
		return agentdef.Definition{}, err
	}
	def, err := agentdef.Parse(body)
	if err != nil || path == "" {
		return def, err
	}
	digest = fmt.Sprintf("sha256:%x", sha256.Sum256(body))
	if path != s.head.DefinitionOrigin || digest != s.head.DefinitionDigest {
		if err := s.log().RecordAgentDefinition(s.ctx(), s.id, s.lease.epoch, path, digest); err != nil {
			return agentdef.Definition{}, err
		}
		s.head.DefinitionOrigin, s.head.DefinitionDigest = path, digest
	}
	return def, nil
}

// refreshAllowed installs a newly committed window's definition and tool authority.
func (s *session) refreshAllowed() {
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil && cp.WindowHead != s.policyHead {
		s.policyHead = cp.WindowHead
		s.base = make([]string, len(cp.WindowHead.Tools))
		for i, t := range cp.WindowHead.Tools {
			s.base[i] = t.Name
		}
		if len(cp.WindowHead.Models) != 0 {
			s.def.Compaction = cp.WindowHead.Compaction
			s.routes, s.setupErr = modelcall.Routes(s.d.cfg.Deployment, agentdef.Definition{
				Name: s.head.Spec.Agent, Models: cp.WindowHead.Models,
			})
		}
	}
}

func (s *session) workspaceTools(names []string) []string {
	var workspace []string
	for _, name := range names {
		if tool, ok := s.d.tools.Lookup(name); ok && tool.Placement == event.PlacementExecutor {
			workspace = append(workspace, name)
		}
	}
	return workspace
}

// newWindowHead reads one definition and resolves the entire next-window policy from it.
// A definition that cannot be read now leaves the last usable window policy in place.
func (s *session) newWindowHead() event.WindowHead {
	head, base, routes, order := s.reqHead, s.base, s.routes, s.def.Compaction
	if s.policyHead != nil {
		previous := *s.policyHead
		previous.WorkspaceAtOpen = s.workspace != nil
		def, err := s.definition(s.head.Spec.Agent, s.head.Spec.AgentDigest)
		if err != nil {
			return previous
		}
		skills, err := agentdef.LoadSkills(s.d.cfg.SkillDirs, def.Skills)
		if err != nil {
			return previous
		}
		routes, err = modelcall.Routes(s.d.cfg.Deployment, def)
		if err != nil || len(routes) == 0 {
			return previous
		}
		head = reqctx.Head{Role: def.Prompt, Rules: s.d.cfg.Rules, Skills: skills}
		base, order = s.d.tools.Allowed(def.Tools, s.bound), def.Compaction
	}
	snapshot := reqctx.WindowHead(head, s.d.tools.Specs(base))
	snapshot.Compaction = order
	snapshot.WorkspaceAtOpen = s.workspace != nil
	snapshot.WorkspaceTools = s.workspaceTools(base)
	for _, r := range routes {
		snapshot.Models = append(snapshot.Models, r.Route.String())
	}
	return snapshot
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

// apply steps the core. A cost limit takes effect only when the core reads cancel_applied,
// so the driver holds model calls from the moment it owes that record until it reads it back.
// The loop does not feed new events while a model call runs; catchUp aborts the call if it
// sees a cancel or close request in the meantime.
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

// step feeds one of the driver's own events and queues its effects.
func (s *session) step(e core.Event) {
	s.queue = append(s.queue, s.apply(e)...)
}

// feed applies one log event, read in seq order: to the window the next request is built from,
// unless the window already holds it (a resume's tail, read with the head row that already holds
// its newest workspace), and as a core event to Step, whose effects are queued when act is set.
func (s *session) feed(ev event.Event, act, inWindow bool) error {
	if ev.Seq <= s.fed {
		return nil
	}
	s.faultSeq = ev.Seq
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
			s.refreshAllowed()
		case event.KindWorkspaceSet:
			set, err := event.Decode[event.WorkspaceSet](ev.Body)
			if err != nil {
				return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
			}
			s.workspace = set.Workspace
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
	case core.Reply, core.Checkpoint:
		if act {
			s.stopAtCostLimit()
		}
	}
	if cp, ok := ce.(core.Checkpoint); ok {
		s.rebase(cp.CoversTo)
		s.forget(cp.CoversTo)
	}
	return nil
}

// stopAtCostLimit puts the cancellation ahead of queued work, including compaction's model call.
// The stopping flag keeps another cost check from queuing the same cancellation before it commits.
func (s *session) stopAtCostLimit() {
	t := s.facts.turn
	if !s.stopping && s.d.cfg.CostLimit > 0 && s.state.Phase == core.Running && s.state.Cancel == core.CancelNone &&
		int64(t.Turn) == s.state.Turn && t.Usage.CostUSD >= s.d.cfg.CostLimit {
		s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
	}
}

// liveOwn says whether the loop hands ev to the live sink when it reads it back: an event this
// lease wrote, but no model reply, which commit hands over at once.
func (s *session) liveOwn(ev event.Event) bool {
	return ev.Author == event.AuthorDriver && ev.Epoch == s.lease.epoch && ev.Kind != event.KindModelReply
}

// flushLive hands the live sink each event this lease wrote that the loop has not read back. A
// write is committed although its read-back failed, and a client streaming the session must see
// it; no later lease hands it over, since each hands over only its own. A read that fails here is
// logged: the client then finds the event in the log when it reads the session again.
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

// index keeps each call's plan, and the executor that started it.
func (s *session) index(ev event.Event) {
	switch ev.Kind {
	case event.KindToolPlanned:
		if p, err := event.Decode[event.ToolPlanned](ev.Body); err == nil {
			s.planned[core.CallID(p.CallID)] = p
		}
	case event.KindToolStarted:
		if st, err := event.Decode[event.ToolStarted](ev.Body); err == nil {
			s.startedOn[core.CallID(st.CallID)] = st.ExecutorID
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

// at is the core state and the facts after the newest event at or before seq, folded from the
// window's base over the events fed since, as a driver that resumed from the log would hold them:
// Step is given the log's events only, with their effects discarded.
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

// rebase moves the base to a checkpoint's covers_to_seq, which its new window opens at.
func (s *session) rebase(coversTo int64) {
	st, f := s.at(coversTo)
	s.origin = snap{seq: coversTo, state: st, facts: f}
	i := slices.IndexFunc(s.since, func(ev replayEvent) bool { return ev.Seq > coversTo })
	if i < 0 {
		i = len(s.since)
	}
	s.since = slices.Clone(s.since[i:])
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
	maps.DeleteFunc(s.terminal, func(seq int64, _ core.Fault) bool { return seq <= coversTo })
}

// catchUp reads the log after the newest seq fed and feeds each event in order. While a model call
// runs it feeds nothing, and a cancel or close request it reads cancels the call.
func (s *session) catchUp() error {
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
			if ev.Kind == event.KindCancelRequested || ev.Kind == event.KindCloseRequested {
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
	return nil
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
	for len(s.queue) > 0 && !s.state.Lost {
		eff := s.queue[0]
		if s.model != nil && runsBeside(eff) {
			return nil
		}
		s.queue = s.queue[1:]
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

// runsBeside says whether eff starts a run beside the session's loop: a model call or a
// compaction.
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
	if s.model != nil || len(s.queue) > 0 || st.Phase != core.Idle || waits || st.Compacting {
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
