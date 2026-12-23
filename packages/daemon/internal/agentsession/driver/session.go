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

	// From the agent definition. setupErr is why the session cannot call a model; each model
	// call then records it as the turn's failure. bound is the tools the session's row limits it
	// to (nil for none); base is the tools its authority allows; allowed is those it may call now:
	// the tools its window's head offers, and only the driver-placed ones while it has no
	// workspace.
	def              agentdef.Definition
	definitionLoaded bool // The definition was read and parsed, even if later setup failed.
	routes           []modelcall.Route
	reqHead          reqctx.Head
	setupErr         error
	bound            []string
	base             []string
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

	state core.State
	// fed is the newest seq the driver has fed to Step, or read up to.
	fed    int64
	window reqctx.Window
	// origin is the core state and the facts as of the window's floor, its checkpoint's
	// covers_to_seq, and since is every event fed after it: the state and facts at a later seq,
	// which the next checkpoint carries, are folded again from them.
	origin snap
	since  []event.Event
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
	callID   string
	mcpDone  chan mcpCallResult
	mcpCalls map[core.CallID]context.CancelFunc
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

// errLeaseLost ends a session's loop whose lease is gone.
var errLeaseLost = errors.New("driver: the lease is lost")

// runSession takes sid's lease, rebuilds the session and drives it until it has no work left, then
// releases the lease. Another driver's live lease, or no such session, is nothing to do. On an
// error the lease is kept until it runs out, so Wake's sweep yields the session again once it has.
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
		// Before the session is let go, every event this lease wrote reaches the live sink, also
		// one whose read-back a shutdown, a failed read or a lost lease cut short.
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
			// A notice names work this loop has not read, or asks for a recovery read.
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
		case r := <-s.mcpDone:
			if err := s.finishMCP(r); err != nil {
				return stop(err)
			}
		case r := <-s.modelDone:
			if err := s.modelFinished(r); err != nil {
				return stop(err)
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
	if err != nil {
		return fmt.Errorf("load: %w", err)
	}
	s.head = loaded.Head
	s.workspace = loaded.Head.Spec.Workspace
	if err := s.loadMCPServers(); err != nil {
		return err
	}
	if err := s.loadInheritedHooks(loaded); err != nil {
		return err
	}
	var floor int64
	var baseFacts facts
	if loaded.Checkpoint != nil {
		s.hookHistory.checkpoint = loaded.Checkpoint.Seq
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
	s.setup()
	for i := range s.window.Events {
		s.window.Events[i].Raw = nil
	}
	s.fed = floor
	s.origin, s.facts = snap{seq: floor, state: s.state, facts: baseFacts}, baseFacts
	// Every plan of the tail is read first, so a reply fed before its calls' plans takes the
	// placement they were planned with.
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
	// A holder that lost its lease before recording the cancellation left only its spend.
	s.stopAtCostLimit()
	if s.head.State == sessionlog.StateEnded {
		// A holder that died between session_ended and the children's close requests left them
		// running; the requests are kept once each.
		return s.closeChildren()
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
	open.Usage, open.Attempts = event.Usage{}, nil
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
	def, err := s.activeDefinition()
	if err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		s.def = agentdef.Definition{Compaction: slices.Clone(agentdef.DefaultCompaction)}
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

// refreshAllowed sets the tools the session may call now, after its window or workspace changed.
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

// placeable is the tools of names a call can run in now: every one in a workspace, the
// driver-placed ones without one.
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

// newWindowHead builds the prompt and tools from one resolved authority. Call it on the
// replacement candidate when opening a new window.
func (s *session) newWindowHead() event.WindowHead {
	result := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.placeable(s.base)))
	if s.extensionErr == nil && (s.setupErr == nil || (s.definitionLoaded && s.head.DefinitionDigest != "")) && s.d.mcp.windowHead != nil {
		result = s.d.mcp.windowHead(s, result, s.def.Tools)
	}
	return result
}

// reconcile asks each executor that holds an unfinished call where it stands: the one that
// started it, else the workspace's. The workspace's executor is asked with no calls too: its
// answer tells it the new epoch, after which it refuses every command of an older one. A started
// call whose executor the log no longer knows is missing. If the executor registry read fails,
// resume returns its error without retrying any executor request. A call that ran in a former
// driver and has no result is missing too: nobody can say how far it got.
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
			// A wrong token does not heal by asking again. The session stops with its lease kept,
			// so it is taken again only once the lease runs out, and each attempt is logged as an
			// error by the loop.
			return rec, fmt.Errorf("executor %s refused the driver's token: %w", id, err)
		}
		s.d.cfg.Logger.Warn("driver: reconcile failed; asking again", "session", s.id, "executor", id, "wait", wait, "error", err)
		if err := s.d.cfg.Clock.Sleep(s.ctx(), wait); err != nil {
			return rec, err
		}
		wait = min(2*wait, 5*time.Second)
	}
}

// reconcileOnce leaves retries to its caller: a renewing driver must not wait for a restart.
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

// apply steps the core. A cost limit takes effect only when the core reads cancel_applied,
// so the driver holds model calls from the moment it owes that record until it reads it back.
// The loop does not feed new events while a model call runs; catchUp aborts the call if it
// sees a cancel or close request in the meantime.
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
	if act && s.d.hooks.beforeFeed != nil {
		if err := s.d.hooks.beforeFeed(s, ev); err != nil {
			return err
		}
	}
	s.fed = ev.Seq
	if s.liveOwn(ev) {
		s.d.live.Committed(ev)
	}
	ev.Raw = nil
	if !inWindow {
		switch ev.Kind {
		case event.KindCheckpoint:
			w, err := reqctx.WindowOf(ev, s.window.Events)
			if err != nil {
				return fmt.Errorf("checkpoint seq %d: %w", ev.Seq, err)
			}
			s.window = w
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

// at is the core state and the facts after the newest event at or before seq, folded from the
// window's base over the events fed since, as a driver that resumed from the log would hold them:
// Step is given the log's events only, with their effects discarded.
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

// rebase moves the base to a checkpoint's covers_to_seq, which its new window opens at.
func (s *session) rebase(coversTo int64) {
	if coversTo <= s.origin.seq {
		return
	}
	st, f := s.at(coversTo)
	s.origin = snap{seq: coversTo, state: st, facts: f}
	i := slices.IndexFunc(s.since, func(ev event.Event) bool { return ev.Seq > coversTo })
	if i < 0 {
		i = len(s.since)
	}
	s.since = slices.Clone(s.since[i:])
	s.hookHistory.compact(coversTo, int(st.Turn))
}

// catchUp reads the log after the newest seq fed and feeds each event in order. While a model call
// runs it feeds nothing, and a cancel or close request it reads cancels the call.
func (s *session) catchUp() error {
	for {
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
		if s.fed >= s.hookHistory.writtenThrough {
			return nil
		}
		if len(evs) == 0 {
			return fmt.Errorf("hook outcomes committed through %d but the log stopped at %d", s.hookHistory.writtenThrough, s.fed)
		}
	}
}

// drain carries out the queued effects in order, stopping at the first that fails.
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

// idle says whether the session has nothing to do until a new event: no turn, no call, no
// compaction or end on its way, and no model call running.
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
