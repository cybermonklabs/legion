package driver

import (
	"context"
	"crypto/sha256"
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

	// From the agent definition. setupErr is why the session cannot call a model; each model
	// call then records it as the turn's failure. bound is the tools the session's row limits it
	// to (nil for none); base is the tools its authority allows, which its window's recorded
	// policy (policyHead) sets once it has one; allowed is those it may call now: base, and only
	// the driver-placed ones while it has no workspace.
	def              agentdef.Definition
	definitionLoaded bool // The definition was read and parsed, even if later setup failed.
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
	extensionGen     int // counts resolutions, so a call sees its hooks change while they run
	bundleSkills     []agentdef.Skill
	bundleAgents     []agentdef.Definition
	probeMCP         bool // Only set on an isolated replacement-window candidate.
	pendingWindow    *windowActivation

	state        core.State
	fed          int64
	window       reqctx.Window
	origin       snap
	since        []replayEvent
	facts        facts
	planned      map[core.CallID]event.ToolPlanned
	replyCalls   map[core.CallID]event.Item
	startedOn    map[core.CallID]string
	incarnations map[string]uuid.UUID
	unregistered map[string]bool
	// terminal is each failed model_reply that ends its turn, with the turn's fault: a failed
	// attempt that another model followed is in the log but ends nothing.
	terminal    map[int64]core.Fault
	queue       []core.Effect
	hookHistory hookHistory

	model     *modelRun
	modelDone chan modelResult
	// retried is the step called again after no route could hold its request; stopping is set
	// while the driver owes a cancel_applied the core has not read yet.
	retried  core.CallModel
	stopping bool
	// callID is the call a driver-side tool runs for, while it runs.
	callID       string
	mcpDone      chan mcpCallResult
	mcpCalls     map[core.CallID]context.CancelFunc
	fixedWarned  bool
	shrinkWarned bool
	scanned      int64
	wrote        atomic.Bool
}

type windowActivation struct {
	seq      int64
	next     *session
	revision *event.WindowDefinition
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
		planned:    map[core.CallID]event.ToolPlanned{},
		replyCalls: map[core.CallID]event.Item{},
		startedOn:  map[core.CallID]string{},
		terminal:   map[int64]core.Fault{},
		modelDone:  make(chan modelResult, 1),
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
	if err := s.loadMCPServers(); err != nil {
		return err
	}
	if err := s.loadInheritedHooks(loaded); err != nil {
		return historyFault(err)
	}
	s.setup()
	if err := s.replay(loaded); err != nil {
		return historyFault(err)
	}
	// The earlier reconciliation, if any, fenced the executor before writing hook facts. It
	// did not see calls whose plans or starts were still ahead in the replay.
	rec, err := s.reconcile()
	if err != nil {
		return err
	}
	wasCompacting := s.state.Compacting
	s.step(core.Recovered{Live: callIDs(rec.Live), Exited: callIDs(rec.Exited), Missing: callIDs(rec.Missing)})
	if s.fed < s.hookHistory.writtenThrough {
		if err := s.catchUp(); err != nil {
			return err
		}
	}
	if err := s.openWindow(); err != nil {
		return err
	}
	// Replay discards a skip's effect; settle that pending request unless catch-up queued
	// the answer. A boundary invalidated by Recovered is not a skip and must be retried.
	if s.head.CompactPending && !wasCompacting && !s.state.Compacting && !slices.ContainsFunc(s.queue, func(e core.Effect) bool {
		_, skipped := e.(core.CompactSkipped)
		return skipped
	}) {
		if err := s.do(core.CompactSkipped{Reason: core.ReasonNothingToCompact}); err != nil {
			return err
		}
	}
	s.stopAtCostLimit()
	if s.head.State == sessionlog.StateEnded {
		return s.closeChildren()
	}
	return nil
}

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
	s.state.Calls = slices.Clone(s.state.Calls)
	return nil
}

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
		// A switch is made with all prior hooks settled. A later checkpoint may
		// leave that switch in the replay tail, so honor the last one in the tail.
		for _, ev := range slices.Backward(loaded.Tail) {
			if ev.Seq < frontier {
				break
			}
			if ev.Kind == event.KindCheckpoint {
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

// openWindow writes the first window, or its first usable definition after a failed setup.
// When there is already a checkpoint, keep its coverage and retained history.
func (s *session) openWindow() error {
	cp := s.window.Checkpoint
	if cp != nil && (s.head.DefinitionDigest != "" || cp.Definition != nil || !s.canRecordDefinition() || s.head.State == sessionlog.StateEnded) {
		return nil
	}
	head := s.newWindowHead()
	if cp == nil {
		open, err := reqctx.Open(head, core.EncodeState(s.origin.state))
		if err != nil {
			return err
		}
		return s.commitWindow(open, s, true)
	}
	open := *cp
	open.Method, open.WindowHead = event.MethodOpen, &head
	open.Usage, open.Attempts, open.HistoryRefusalSeq = event.Usage{}, nil, 0
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, open)
	if err != nil {
		return err
	}
	return s.commitWindow(ev, s, true)
}

func (s *session) canRecordDefinition() bool {
	spec := s.head.Spec
	return spec.AgentDigest == "" && !spec.HasClientDefinition() && s.def.Path != "" &&
		s.setupErr == nil && s.extensionErr == nil
}

// setup reads the session's agent definition: its routes, the head of its requests, its tools and
// its recursion limit. A child holds exactly the tools its row lists, within its definition's; a
// root is bounded by its row's list only when it holds one. A root whose row holds no recursion
// limit takes the driver's. A window's recorded policy, once replay reads it, governs its tools,
// routes and compaction order (refreshAllowed).
func (s *session) setup() {
	spec := s.head.Spec
	if spec.Parent != nil || len(spec.Tools) > 0 {
		s.bound = append([]string{}, spec.Tools...)
	}
	s.depth = spec.Depth
	if spec.Parent == nil && s.depth == 0 {
		s.depth = s.d.cfg.Depth
	}
	def, err := s.activeDefinition()
	if err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		s.def = agentdef.Definition{Bundles: []string{}, Compaction: slices.Clone(agentdef.DefaultCompaction)}
		s.base = s.d.tools.Allowed([]string{}, s.bound)
		return
	}
	s.configureDefinition(def)
}

func (s *session) configureDefinition(def agentdef.Definition) {
	var err error
	spec := s.head.Spec
	s.def, s.definitionLoaded = def, true
	s.extensionErr = s.resolveExtensions()
	s.base = s.d.tools.Allowed(def.Tools, s.bound)
	s.reqHead = reqctx.Head{Role: def.Prompt, Rules: s.d.cfg.Rules}
	if s.reqHead.Skills, err = agentdef.LoadSkills(s.d.cfg.SkillDirs, def.Skills, s.bundleSkills...); err != nil {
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

// definition reads either the current deployment file or the exact bytes pinned at creation.
func (s *session) definition() (agentdef.Definition, error) {
	spec := s.head.Spec
	if spec.HasClientDefinition() && spec.AgentDigest == "" {
		return agentdef.Definition{}, errors.New("embedded definition has no pinned body")
	}
	if spec.AgentDigest != "" {
		_, body, err := s.log().AgentDefinition(s.ctx(), spec.AgentDigest)
		if err != nil {
			return agentdef.Definition{}, err
		}
		parse := agentdef.Parse
		if len(spec.AgentModels) != 0 {
			parse = agentdef.ParseBundleAgent
		}
		def, err := parse(body)
		if len(spec.AgentModels) != 0 {
			def.Models = spec.AgentModels
		}
		if !spec.HasClientDefinition() {
			def.Path = spec.AgentOrigin
		}
		return def, err
	}
	var def agentdef.Definition
	var found bool
	for _, b := range s.d.cfg.Bundles {
		if def, found = bundledAgent(b.Agents, spec.Agent); found {
			break
		}
	}
	if !found {
		var err error
		def, err = s.d.cfg.Agents(spec.Agent)
		if err != nil {
			return agentdef.Definition{}, err
		}
	}
	return def, nil
}

// activeDefinition restores the stored revision named by the session or its window, not the
// current file. A legacy window without stored bytes can use only a file matching its provenance.
func (s *session) activeDefinition() (agentdef.Definition, error) {
	h := s.head
	if cp := s.window.Checkpoint; h.DefinitionDigest == "" && cp != nil && cp.Definition != nil {
		h.DefinitionOrigin, h.DefinitionDigest = cp.Definition.Origin, cp.Definition.Digest
	}
	if h.Spec.AgentDigest != "" || h.DefinitionDigest == "" || h.CheckpointSeq == 0 {
		return s.definition()
	}
	_, raw, err := s.log().AgentDefinition(s.ctx(), h.DefinitionDigest)
	if err == nil {
		def, err := agentdef.Parse(raw)
		def.Path = h.DefinitionOrigin
		return def, err
	}
	if !errors.Is(err, sessionlog.ErrNoDefinition) {
		return agentdef.Definition{}, err
	}
	def, err := s.definition()
	if err != nil {
		return agentdef.Definition{}, err
	}
	if def.Path != h.DefinitionOrigin || definitionDigest(def.Raw) != h.DefinitionDigest {
		return agentdef.Definition{}, errors.New("the active legacy window's definition is no longer available")
	}
	return def, nil
}

func definitionDigest(body []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(body))
}

// replacementWindow resolves a candidate without installing it on the active session.
// In particular pinned definitions never read a deployment file, even if its name matches.
func (s *session) replacementWindow() *session {
	if s.head.Spec.AgentDigest != "" || s.head.Spec.HasClientDefinition() {
		return s
	}
	// Compaction itself can happen with work in flight. Changing authority must
	// wait for a window with no reply or tool result that could still need a hook.
	if s.model != nil || slices.ContainsFunc(s.state.Calls, func(c core.Call) bool { return c.Status != core.Done }) {
		return s
	}
	def, err := s.definition()
	if err != nil {
		s.warnDefinitionReload(err)
		return s
	}
	if def.Path == "" {
		s.warnDefinitionReload(errors.New("replacement definition has no deployment path"))
		return s
	}
	next := &session{d: s.d, lease: s.lease, id: s.id, head: s.head, workspace: s.workspace,
		bound: s.bound, inheritedHooks: s.inheritedHooks, clientServers: s.clientServers}
	next.configureDefinition(def)
	if next.setupErr != nil || next.extensionErr != nil {
		s.warnDefinitionReload(errors.Join(next.setupErr, next.extensionErr))
		return s
	}
	// An unchanged definition can refresh the tools listed by its existing servers. A
	// replacement gets disposable discovery connections, never the active call connections.
	next.probeMCP = def.Path != s.head.DefinitionOrigin || definitionDigest(def.Raw) != s.head.DefinitionDigest
	return next
}

func (s *session) warnDefinitionReload(err error) {
	s.d.cfg.Logger.Warn("driver: keeping active window definition", "session", s.id, "agent", s.head.Spec.Agent, "error", err)
}

func (s *session) commitWindow(ev event.Event, next *session, opening bool) error {
	var revision *event.WindowDefinition
	if (opening || next != s) && next.canRecordDefinition() {
		def := next.def
		digest := definitionDigest(def.Raw)
		if digest != s.head.DefinitionDigest || def.Path != s.head.DefinitionOrigin {
			stored, err := s.log().PutAgentDefinition(s.ctx(), s.head.Spec.Agent, def.Raw)
			if err != nil {
				return err
			}
			if stored != digest {
				return errors.New("stored window definition has a different digest")
			}
			revision = &event.WindowDefinition{Origin: def.Path, Digest: digest}
			body, err := event.Decode[event.Checkpoint](ev.Body)
			if err != nil {
				return err
			}
			body.Definition = revision
			ev, err = event.New(event.KindCheckpoint, event.AuthorDriver, body)
			if err != nil {
				return err
			}
		}
	}
	seq, err := s.commit(ev)
	if err != nil {
		return err
	}
	s.pendingWindow = &windowActivation{seq: seq, next: next, revision: revision}
	return s.catchUp()
}

// activateWindow runs at the checkpoint in log order, before effects from its window.
func (s *session) activateWindow(seq int64) {
	a := s.pendingWindow
	if a == nil || a.seq != seq {
		return
	}
	s.pendingWindow = nil
	next, revision := a.next, a.revision
	if revision != nil {
		s.head.DefinitionOrigin, s.head.DefinitionDigest = revision.Origin, revision.Digest
	}
	if next != s {
		s.def, s.routes, s.reqHead, s.base = next.def, next.routes, next.reqHead, next.base
		s.definitionLoaded = next.definitionLoaded
		s.setupErr = next.setupErr
		s.extensionErr = s.resolveExtensions()
	}
}

// refreshAllowed takes the window's recorded policy when its checkpoint changed, and sets the tools
// the session may call now, after its window or workspace changed. The window's models govern its
// routes; a definition that could not be read keeps its failure.
func (s *session) refreshAllowed() {
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil && cp.WindowHead != s.policyHead {
		s.policyHead = cp.WindowHead
		s.base = make([]string, len(cp.WindowHead.Tools))
		for i, t := range cp.WindowHead.Tools {
			s.base[i] = t.Name
		}
		if len(cp.WindowHead.Models) != 0 {
			s.def.Compaction = cp.WindowHead.Compaction
			var err error
			s.routes, err = modelcall.Routes(s.d.cfg.Deployment, agentdef.Definition{
				Name: s.head.Spec.Agent, Models: cp.WindowHead.Models,
			})
			if s.definitionLoaded {
				s.setupErr = err
			}
		}
	}
	s.allowed = s.placeable(s.base)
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

func (s *session) placeable(names []string) []string {
	if s.workspace != nil {
		return names
	}
	return slices.DeleteFunc(slices.Clone(names), func(name string) bool {
		if mcp := s.mcpTool(name); mcp != nil {
			return mcp.Placement != event.PlacementDriver
		}
		t, ok := s.d.tools.Lookup(name)
		return !ok || t.Placement != event.PlacementDriver
	})
}

// newWindowHead builds the prompt, tools and policy from one resolved authority. Call it on the
// replacement candidate when opening a new window. The head declares every tool the authority
// allows and names the workspace ones, which a request withdraws while no workspace is attached.
// A session whose setup failed keeps its window's recorded policy.
func (s *session) newWindowHead() event.WindowHead {
	return s.windowHead(s.d.mcp.windowHead)
}

// sizingWindowHead is the head newWindowHead builds, with the MCP tools and server states the
// window's head lists in place of a new listing. A check that only sizes the next window so asks
// no MCP server and no executor.
func (s *session) sizingWindowHead() event.WindowHead {
	if s.d.mcp.windowHead == nil {
		return s.windowHead(nil)
	}
	return s.windowHead(withWindowMCP)
}

func (s *session) windowHead(mcpHead func(*session, event.WindowHead, []string) event.WindowHead) event.WindowHead {
	if s.policyHead != nil && s.setupErr != nil {
		previous := *s.policyHead
		previous.WorkspaceAtOpen = s.workspace != nil
		return previous
	}
	defined := s.def.Tools
	if !s.definitionLoaded {
		defined = []string{}
	}
	declared := s.d.tools.Allowed(defined, s.bound)
	head := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(declared))
	if s.extensionErr == nil && (s.setupErr == nil || (s.definitionLoaded && s.head.DefinitionDigest != "")) && mcpHead != nil {
		head = mcpHead(s, head, s.def.Tools)
	}
	head.Compaction = s.def.Compaction
	head.WorkspaceAtOpen = s.workspace != nil
	head.WorkspaceTools = s.workspaceTools(declared)
	for _, t := range head.Tools {
		if t.MCP != nil && t.MCP.Placement == event.PlacementExecutor {
			head.WorkspaceTools = append(head.WorkspaceTools, t.Name)
		}
	}
	for _, r := range s.routes {
		head.Models = append(head.Models, r.Route.String())
	}
	return head
}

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
	if act && s.d.hooks.beforeFeed != nil {
		if err := ev.CheckLayout(); err != nil {
			return err
		}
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
	if ce != nil {
		effects := s.apply(ce)
		if act {
			s.queue = append(s.queue, effects...)
		}
	}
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
		}
	case event.KindToolStarted:
		if st, err := event.Decode[event.ToolStarted](ev.Body); err == nil {
			s.startedOn[core.CallID(st.CallID)] = st.ExecutorID
		}
	}
}

type replayEvent struct {
	event.Event
	wake   bool
	reply  *event.ModelReply
	result *event.ToolResult
}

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

func runsBeside(eff core.Effect) bool {
	switch eff.(type) {
	case core.CallModel, core.Compact:
		return true
	}
	return false
}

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
