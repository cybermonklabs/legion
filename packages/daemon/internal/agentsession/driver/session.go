package driver

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/agentdef"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/executor"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/reqctx"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
	core "github.com/cybermonklabs/legion/packages/daemon/internal/core/agentsession"
)

const releaseBound = 5 * time.Second

type session struct {
	d     *Driver
	entry *entry
	id    uuid.UUID
	lease *lease
	head  sessionlog.Head

	def       agentdef.Definition
	routes    []modelcall.Route
	reqHead   reqctx.Head
	setupErr  error
	bound     []string
	base      []string
	allowed   []string
	depth     int
	workspace *event.WorkspaceRef

	state        core.State
	fed          int64
	window       reqctx.Window
	origin       snap
	since        []event.Event
	facts        facts
	planned      map[core.CallID]event.ToolPlanned
	replyCalls   map[core.CallID]event.Item
	startedOn    map[core.CallID]string
	incarnations map[string]uuid.UUID
	unregistered map[string]bool
	terminal     map[int64]core.Fault
	queue        []core.Effect

	model     *modelRun
	modelDone chan modelResult
	retried   core.CallModel
	stopping  bool
	callID    string
}

type snap struct {
	seq   int64
	state core.State
	facts facts
}

var errLeaseLost = errors.New("driver: the lease is lost")

func (d *Driver) runSession(ctx context.Context, sid uuid.UUID, e *entry) error {
	epoch, err := d.cfg.Log.Acquire(ctx, sid, d.cfg.Owner)
	switch {
	case errors.Is(err, sessionlog.ErrHeld), errors.Is(err, sessionlog.ErrNoSession):
		return nil
	case err != nil:
		return fmt.Errorf("acquire: %w", err)
	}
	l := d.hold(ctx, sid, epoch)
	defer l.end()
	s := &session{
		d: d, entry: e, id: sid, lease: l,
		planned:    map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{},
		startedOn:  map[core.CallID]string{},
		terminal:   map[int64]core.Fault{},
		modelDone:  make(chan modelResult, 1),
	}
	release := true
	defer func() {
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseBound)
		defer cancel()
		s.flushLive(bound)
		if !release || l.isLost() {
			return
		}
		if err := d.cfg.Log.Release(bound, sid, epoch); err != nil && !errors.Is(err, sessionlog.ErrFenced) {
			d.cfg.Logger.Warn("driver: release", "session", sid, "epoch", epoch, "error", err)
		}
	}()
	stop := func(err error) error {
		switch {
		case errors.Is(err, errLeaseLost), s.isLost(err):
			s.loseLease()
			release = false
			return nil
		case ctx.Err() != nil:
			return nil
		}
		release = false
		return err
	}
	if err := s.resume(); err != nil {
		return stop(err)
	}
	for {
		if err := s.drain(); err != nil {
			return stop(err)
		}
		if s.state.Lost {
			return stop(errLeaseLost)
		}
		if s.idle() {
			if d.leave(e, s.fed) {
				return nil
			}
			if err := s.catchUp(); err != nil {
				return stop(err)
			}
			continue
		}
		select {
		case <-ctx.Done():
			return nil
		case <-l.lost:
			return stop(errLeaseLost)
		case <-l.renewed:
			if err := s.checkIncarnations(); err != nil {
				return stop(err)
			}
		case <-s.entry.kick:
			if !d.wants(s.entry, s.fed) {
				continue
			}
			if err := s.catchUp(); err != nil {
				return stop(err)
			}
		case r := <-s.modelDone:
			if err := s.modelFinished(r); err != nil {
				return stop(err)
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
	loaded, err := s.log().Load(s.ctx(), s.id)
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	s.head = loaded.Head
	s.workspace = loaded.Head.Spec.Workspace
	s.setup()
	var floor int64
	var baseFacts facts
	if loaded.Checkpoint != nil {
		cp, err := event.Decode[event.Checkpoint](loaded.Checkpoint.Body)
		if err != nil {
			return fmt.Errorf("checkpoint seq %d: %w", loaded.Checkpoint.Seq, err)
		}
		if s.state, err = core.Init(cp.CoreState); err != nil {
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
	for i := range s.window.Events {
		s.window.Events[i].Raw = nil
	}
	s.fed = floor
	s.origin, s.facts = snap{seq: floor, state: s.state, facts: baseFacts}, baseFacts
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
	if s.head.State == sessionlog.StateEnded {
		return s.closeChildren()
	}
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
	names := s.base
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil {
		names = make([]string, len(cp.WindowHead.Tools))
		for i, t := range cp.WindowHead.Tools {
			names[i] = t.Name
		}
	}
	s.allowed = s.placeable(names)
}

func (s *session) placeable(names []string) []string {
	if s.workspace != nil {
		return names
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		t, ok := s.d.tools.Lookup(name)
		return !ok || t.Placement != event.PlacementDriver
	})
}

func (s *session) newWindowHead() event.WindowHead {
	head, base := s.reqHead, s.base
	if def, err := s.definition(s.head.Spec.Agent, s.head.Spec.AgentDigest); err == nil {
		if skills, err := agentdef.LoadSkills(s.d.cfg.SkillDirs, def.Skills); err == nil {
			head = reqctx.Head{Role: def.Prompt, Rules: s.d.cfg.Rules, Skills: skills}
			base = s.d.tools.Allowed(def.Tools, s.bound)
		}
	}
	return reqctx.WindowHead(head, s.d.tools.Specs(s.placeable(base)))
}

func (s *session) reconcile() (executor.Reconciliation, error) {
	byExecutor := map[string][]string{}
	if s.workspace != nil {
		byExecutor[s.workspace.ExecutorID] = []string{}
	}
	var out executor.Reconciliation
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
		seen, err = s.log().ExecutorIncarnations(s.ctx(), slices.Collect(maps.Keys(byExecutor)))
		if err != nil {
			return out, err
		}
	}
	for id, calls := range byExecutor {
		rec, err := s.reconcileOn(id, calls)
		if err != nil {
			return out, err
		}
		s.recordIncarnation(id, seen)
		out.Live = append(out.Live, rec.Live...)
		out.Exited = append(out.Exited, rec.Exited...)
		out.Missing = append(out.Missing, rec.Missing...)
	}
	return out, nil
}

func (s *session) reconcileOn(id string, calls []string) (executor.Reconciliation, error) {
	wait := 100 * time.Millisecond
	for {
		rec, err := s.reconcileOnce(id, calls)
		if err == nil || s.isLost(err) || s.ctx().Err() != nil {
			return rec, err
		}
		if errors.Is(err, executor.ErrUnauthorized) {
			return rec, fmt.Errorf("executor %s refused the driver's token: %w", id, err)
		}
		s.d.cfg.Logger.Warn("driver: reconcile failed; asking again", "session", s.id, "executor", id, "wait", wait, "error", err)
		if err := s.d.cfg.Clock.Sleep(s.ctx(), wait); err != nil {
			return rec, err
		}
		wait = min(2*wait, 5*time.Second)
	}
}

func (s *session) reconcileOnce(id string, calls []string) (executor.Reconciliation, error) {
	ex, err := s.d.cfg.CurrentExecutor(s.ctx(), id)
	if errors.Is(err, sessionlog.ErrNoExecutor) {
		return executor.Reconciliation{Missing: calls}, nil
	}
	if err != nil {
		return executor.Reconciliation{}, err
	}
	return ex.Reconcile(s.ctx(), executor.Reconcile{Session: s.id, Epoch: s.lease.epoch, Calls: calls})
}

func (s *session) apply(e core.Event) []core.Effect {
	if s.d.cfg.Stepped != nil {
		s.d.cfg.Stepped(s.id, s.state, e)
	}
	var effects []core.Effect
	s.state, effects = core.Step(s.state, e)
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
	s.fed = ev.Seq
	if s.liveOwn(ev) {
		s.d.live.Committed(ev)
	}
	ev.Raw = nil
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
			s.refreshAllowed()
			s.window.Append(ev)
		default:
			s.window.Append(ev)
		}
	}
	s.index(ev)
	ce, err := s.translate(ev)
	if err != nil {
		return fmt.Errorf("seq %d (%s): %w", ev.Seq, ev.Kind, err)
	}
	if ce != nil {
		effects := s.apply(ce)
		if act {
			s.queue = append(s.queue, effects...)
		}
	}
	s.since = append(s.since, ev)
	s.facts = s.facts.add(ev, s.planned)
	switch ce.(type) {
	case core.Reply, core.Checkpoint:
		if act {
			s.stopAtCostLimit()
		}
	}
	if cp, ok := ce.(core.Checkpoint); ok {
		s.rebase(cp.CoversTo)
	}
	return nil
}

func (s *session) stopAtCostLimit() {
	t := s.facts.turn
	if !s.stopping && s.d.cfg.CostLimit > 0 && s.state.Phase == core.Running && s.state.Cancel == core.CancelNone &&
		int64(t.Turn) == s.state.Turn && t.Usage.CostUSD >= s.d.cfg.CostLimit {
		s.queue = slices.Insert(s.queue, 0, s.apply(core.LimitReached{Turn: s.state.Turn})...)
	}
}

func (s *session) liveOwn(ev event.Event) bool {
	return ev.Author == event.AuthorDriver && ev.Epoch == s.lease.epoch && ev.Kind != event.KindModelReply
}

func (s *session) flushLive(ctx context.Context) {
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

func (s *session) at(seq int64) (core.State, facts) {
	st, f := s.origin.state, s.origin.facts
	for _, ev := range s.since {
		if ev.Seq > seq {
			break
		}
		if ce, err := s.translate(ev); err == nil && ce != nil {
			st, _ = core.Step(st, ce)
		}
		f = f.add(ev, s.planned)
	}
	return st, f
}

func (s *session) rebase(coversTo int64) {
	st, f := s.at(coversTo)
	s.origin = snap{seq: coversTo, state: st, facts: f}
	i := slices.IndexFunc(s.since, func(ev event.Event) bool { return ev.Seq > coversTo })
	if i < 0 {
		i = len(s.since)
	}
	s.since = slices.Clone(s.since[i:])
}

func (s *session) catchUp() error {
	evs, err := s.log().Range(s.ctx(), s.id, s.fed+1, math.MaxInt64)
	if err != nil {
		return fmt.Errorf("read the log after seq %d: %w", s.fed, err)
	}
	if s.model != nil {
		for _, ev := range evs {
			if ev.Kind == event.KindCancelRequested || ev.Kind == event.KindCloseRequested {
				s.model.stop()
			}
		}
		return nil
	}
	for _, ev := range evs {
		if err := s.feed(ev, true, false); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) drain() error {
	for len(s.queue) > 0 && !s.state.Lost {
		eff := s.queue[0]
		s.queue = s.queue[1:]
		if err := s.do(eff); err != nil {
			return err
		}
	}
	return nil
}

func (s *session) idle() bool {
	st := s.state
	if s.model != nil || len(s.queue) > 0 || st.Phase != core.Idle || len(st.Waiting) > 0 || st.Compacting {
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
