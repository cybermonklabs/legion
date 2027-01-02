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
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

const releaseBound = 5 * time.Second

type session struct {
	d          *Driver
	entry      *entry
	id         uuid.UUID
	lease      *lease
	head       sessionlog.Head
	historySeq int64
	faultSeq   int64

	def        agentdef.Definition
	routes     []modelcall.Route
	reqHead    reqctx.Head
	setupErr   error
	bound      []string
	base       []string
	policyHead *event.WindowHead
	depth      int
	workspace  *event.WorkspaceRef

	state              core.State
	fed                int64
	window             reqctx.Window
	origin             snap
	since              []replayEvent
	facts              facts
	planned            map[core.CallID]event.ToolPlanned
	replyCalls         map[core.CallID]event.Item
	startedOn          map[core.CallID]string
	startedIncarnation map[core.CallID]string
	incarnations       map[string]uuid.UUID
	unregistered       map[string]bool
	terminal           map[int64]core.Fault
	queue              []core.Effect

	model              *modelRun
	modelDone          chan modelResult
	retried            core.CallModel
	manual             manualCompaction
	retryStopsOnNotice bool
	recaptured         bool
	stopping           bool
	callID             string
	fixedWarned        bool
	shrinkWarned       bool
	scanned            int64
	wrote              atomic.Bool
}

type snap struct {
	seq   int64
	state core.State
	facts facts
}

var errLeaseLost = errors.New("driver: the lease is lost")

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
		planned:            map[core.CallID]event.ToolPlanned{},
		replyCalls:         map[core.CallID]event.Item{},
		startedOn:          map[core.CallID]string{},
		startedIncarnation: map[core.CallID]string{},
		terminal:           map[int64]core.Fault{},
		modelDone:          make(chan modelResult, 1),
	}
	err = s.runHeld(ctx)
	l.stop()
	switch {
	case errors.Is(err, errLeaseLost), s.isLost(err):
		if !l.markStored() {
			d.forget(ctx, sid, epoch)
		}
		return nil
	case ctx.Err() != nil:
		err = nil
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
		case <-s.entry.kick:
			if !d.wants(s.entry, s.fed) {
				continue
			}
			if err := s.catchUp(); err != nil {
				return err
			}
			if err := s.retryStopsAfterNotice(); err != nil {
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
	return errors.Is(err, sessionlog.ErrFenced) || errors.Is(err, command.ErrStale) ||
		(s.lease.isLost() && errors.Is(err, context.Canceled))
}

func (s *session) loseLease() {
	s.apply(core.LeaseLost{})
	s.queue = nil
	s.lease.lose()
}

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
	if err := s.restoreManualCompaction(); err != nil {
		return historyFault(err)
	}
	rec, err := s.reconcile()
	if err != nil {
		return err
	}
	s.step(core.Recovered{Live: callIDs(rec.Live), Exited: callIDs(rec.Exited), Missing: callIDs(rec.Missing)})
	if loaded.Checkpoint == nil {
		open, err := reqctx.Open(s.newWindowHead(), core.EncodeState(s.origin.state))
		if err != nil {
			return err
		}
		if err := s.writeEvent(open); err != nil {
			return err
		}
	}
	s.stopAtCostLimit()
	return nil
}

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
		return
	}
	def, err := s.definition(spec.Agent, spec.AgentDigest)
	if err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		s.def = agentdef.Definition{Compaction: slices.Clone(agentdef.DefaultCompaction)}
		s.base = s.allowed([]string{})
		return
	}
	s.def = def
	s.base = s.allowed(def.Tools)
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

func (s *session) allowed(defined []string) []string {
	names := s.d.tools.Allowed(defined, s.bound)
	if s.head.Spec.Parent == nil {
		names = slices.DeleteFunc(names, func(name string) bool { return name == tools.SendResult })
	}
	return names
}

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
		base, order = s.allowed(def.Tools), def.Compaction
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

func (s *session) reconcile() (command.Reconciliation, error) {
	byExecutor := map[string][]string{}
	if s.workspace != nil {
		byExecutor[s.workspace.ExecutorID] = []string{}
	}
	var out command.Reconciliation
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
		if c.Status == core.Started && s.callFenced(s.head, c.ID) {
			out.Missing = append(out.Missing, string(c.ID))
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

func (s *session) reconcileOnce(id string, calls []string) (command.Reconciliation, error) {
	ctx, cancel := s.d.cfg.Clock.WithTimeout(s.ctx(), DefaultExecutorCallTimeout)
	defer cancel()
	return s.reconcileWith(ctx, id, calls)
}

func (s *session) reconcileWith(ctx context.Context, id string, calls []string) (command.Reconciliation, error) {
	ex, err := s.d.cfg.CurrentExecutor(ctx, id)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return command.Reconciliation{Missing: calls}, nil
	}
	if err != nil {
		return command.Reconciliation{}, err
	}
	result, err := ex.Reconcile(ctx, command.Reconcile{Session: s.id, Epoch: s.lease.epoch, Calls: calls})
	if errors.Is(err, command.ErrRecordDirLost) {
		return command.Reconciliation{Missing: calls}, nil
	}
	return result, err
}

func (s *session) apply(e core.Event) []core.Effect {
	if observe := s.d.cfg.Stepped; observe != nil {
		observe(s.id, cloneCoreState(s.state), e)
	}
	effects := core.StepOwned(&s.state, e)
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
			if ev.Kind == event.KindCancelRequested ||
				((ev.Kind == event.KindStopRequested || ev.Kind == event.KindHoldSet) && s.model.turn != 0) {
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

func (s *session) drain() error {
	for !s.state.Lost {
		// A requested compaction starts only after a queued cancel is recorded: the cancel a
		// reply at the cost limit queued must commit, and reach the state, before the compaction
		// builds its summary call, or that call is built for a turn still running at its limit.
		if s.manual.seq != 0 && s.model == nil && !s.state.Compacting && !cancelQueued(s.queue) {
			started, err := s.startManualCompaction()
			if err != nil {
				return err
			}
			if started {
				if s.model != nil {
					return nil
				}
				continue
			}
		}
		if len(s.queue) == 0 {
			break
		}
		eff := s.queue[0]
		if _, completes := eff.(core.CompleteStop); completes && s.manual.seq != 0 && s.model != nil {
			return nil
		}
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

func runsBeside(eff core.Effect) bool {
	switch eff.(type) {
	case core.CallModel, core.Compact:
		return true
	}
	return false
}

// cancelQueued says whether the queue holds a cancel not yet applied.
func cancelQueued(queue []core.Effect) bool {
	return slices.ContainsFunc(queue, func(eff core.Effect) bool {
		_, ok := eff.(core.ApplyCancel)
		return ok
	})
}

func (s *session) idle() bool {
	st := s.state
	waits := len(st.Waiting) > 0 && len(st.Stops) == 0 && len(st.Held) == 0
	if s.model != nil || len(s.queue) > 0 || s.manual.seq != 0 || st.Phase != core.Idle || waits || st.Compacting {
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
