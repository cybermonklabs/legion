package driver

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

type windowActivation struct {
	seq      int64
	next     *session
	revision *event.WindowDefinition
}

func (s *session) setup() {
	spec := s.head.Spec
	if spec.Parent != nil || len(spec.Tools) > 0 {
		s.bound = append([]string{}, spec.Tools...)
	}
	if fork := spec.Fork; fork != nil && fork.Keep != nil {
		if s.bound == nil {
			s.bound = fork.Keep
		} else {
			s.bound = slices.DeleteFunc(s.bound, func(name string) bool { return !slices.Contains(fork.Keep, name) })
		}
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
	if s.d.cfg.Budgets.Limit(spec.BudgetKey) > 0 {
		if err := s.d.cfg.Deployment.RequirePrices(def); err != nil {
			s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
			return
		}
	}
	if s.routes, err = modelcall.Routes(s.d.cfg.Deployment, def); err != nil {
		s.setupErr = fmt.Errorf("agent %q: %w", spec.Agent, err)
		return
	}
	if len(s.routes) == 0 {
		s.setupErr = fmt.Errorf("agent %q resolves to no model", spec.Agent)
	}
}

// definition reads the current deployment file or the exact bytes pinned at creation.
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
		if definitionDigest(body) != spec.AgentDigest {
			return agentdef.Definition{}, errors.New("the pinned definition's bytes do not match its digest")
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
	if spec.Fork != nil {
		return agentdef.Definition{}, sessionlog.ErrNoDefinition
	}
	for _, b := range s.d.cfg.Bundles {
		if def, ok := bundledAgent(b.Agents, spec.Agent); ok {
			return def, nil
		}
	}
	return s.d.cfg.Agents(spec.Agent)
}

// activeDefinition uses the stored revision, not the current file. An old window with a digest
// but no stored bytes can only use a file that exactly matches its recorded provenance.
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
		if definitionDigest(raw) != h.DefinitionDigest {
			return agentdef.Definition{}, errors.New("the active definition's bytes do not match its digest")
		}
		s.definitionStored = true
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

func (s *session) canRecordDefinition() bool {
	spec := s.head.Spec
	return spec.Fork == nil && spec.AgentDigest == "" && !spec.HasClientDefinition() && s.def.Path != "" &&
		s.setupErr == nil && s.extensionErr == nil
}

func (s *session) windowBusy() bool {
	return s.model != nil || slices.ContainsFunc(s.state.Calls, func(c core.Call) bool { return c.Status != core.Done })
}

// replacementWindow resolves the next definition without changing the active one. Always leave
// enough time for the active hooks to handle their own model replies and tool results.
func (s *session) replacementWindow() *session {
	if s.head.Spec.Fork != nil || s.head.Spec.AgentDigest != "" || s.head.Spec.HasClientDefinition() || s.windowBusy() {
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
	next.probeMCP = def.Path != s.head.DefinitionOrigin || definitionDigest(def.Raw) != s.head.DefinitionDigest
	return next
}

func (s *session) warnDefinitionReload(err error) {
	s.d.cfg.Logger.Warn("driver: keeping active window definition", "session", s.id, "agent", s.head.Spec.Agent, "error", err)
}

// stampWindowDefinition stores content by digest. Only writing the checkpoint publishes it as
// the session's definition; a failed checkpoint write leaves the active revision unchanged.
func (s *session) stampWindowDefinition(cp *event.Checkpoint, next *session) error {
	if !next.canRecordDefinition() {
		return nil
	}
	def := next.def
	digest := definitionDigest(def.Raw)
	if !s.definitionStored || digest != s.head.DefinitionDigest {
		stored, err := s.log().PutAgentDefinition(s.ctx(), s.head.Spec.Agent, def.Raw)
		if err != nil {
			return err
		}
		if stored != digest {
			return errors.New("stored window definition has a different digest")
		}
	}
	cp.Definition = &event.WindowDefinition{Origin: def.Path, Digest: digest}
	return nil
}

// openWindow writes the initial policy, or the first usable policy after a failed setup. It
// does not cover new events, answer a compaction request, or change the retained opening items.
func (s *session) openWindow() error {
	previous := s.window.Checkpoint
	if previous != nil && (previous.Rewind != nil || s.head.DefinitionDigest != "" || previous.Definition != nil ||
		!s.canRecordDefinition() || s.head.State == sessionlog.StateEnded || s.windowBusy()) {
		return nil
	}
	head := s.newWindowHead(windowWithdrawal(previous))
	cp := event.Checkpoint{Method: event.MethodOpen, CoreStateVersion: core.StateVersion,
		CoreState: core.EncodeState(s.origin.state), WindowHead: &head, WindowItems: []event.Item{}}
	var raw []byte
	var frames [][]byte
	if previous != nil {
		cp = *previous
		cp.Method, cp.WindowHead = event.MethodOpen, &head
		cp.Usage, cp.Attempts = nil, nil
		cp.RequestSeq, cp.HistoryRefusalSeq = 0, 0
		cp.Fork, cp.Rewind, cp.InheritedHooks = nil, nil, nil
		if previous.RemoteItem() {
			cp.OpensWith, raw = event.MethodRemote, s.window.CheckpointRaw
		}
		if previous.Frames != 0 {
			var err error
			frames, err = s.log().Frames(s.ctx(), s.id, s.window.OpenedAt)
			if err != nil {
				return err
			}
		}
	}
	if err := s.stampWindowDefinition(&cp, s); err != nil {
		return err
	}
	ev, err := event.New(event.KindCheckpoint, event.AuthorDriver, cp)
	if err != nil {
		return err
	}
	ev.Raw = raw
	var seq int64
	if len(frames) == 0 {
		seq, err = s.commit(ev)
	} else {
		seq, err = s.log().WriteFramed(s.ctx(), s.id, s.lease.epoch, ev, frames)
	}
	if err != nil {
		return err
	}
	s.wrote.Store(true)
	if cp.Definition != nil {
		s.pendingWindow = &windowActivation{seq: seq, next: s, revision: cp.Definition}
	}
	return s.catchUp()
}

// activateWindow runs at the committed checkpoint in log order, before effects from its window.
func (s *session) activateWindow(seq int64) {
	a := s.pendingWindow
	if a == nil || a.seq != seq {
		return
	}
	s.pendingWindow = nil
	if rev := a.revision; rev != nil {
		s.head.DefinitionOrigin, s.head.DefinitionDigest = rev.Origin, rev.Digest
		s.definitionStored = true
	}
	if next := a.next; next != s {
		s.def, s.routes, s.reqHead = next.def, next.routes, next.reqHead
		s.definitionLoaded, s.setupErr = next.definitionLoaded, next.setupErr
		// A workspace change can commit while the compaction worker runs.
		s.extensionErr = s.resolveExtensions()
	}
}

func (s *session) refreshAllowed() {
	if cp := s.window.Checkpoint; cp != nil && cp.WindowHead != nil && cp.WindowHead != s.policyHead {
		s.policyHead = cp.WindowHead
		s.base = reqctx.WindowToolNames(*cp.WindowHead, cp.AfterItems, cp.WindowItems)
		if s.bound != nil {
			s.base = slices.DeleteFunc(s.base, func(name string) bool {
				if tool := s.mcpTool(name); tool != nil {
					return !tools.MCPAllowed(s.bound, tool.Server, name)
				}
				return !slices.Contains(s.bound, name)
			})
		}
		if len(cp.WindowHead.Models) != 0 {
			s.def.Compaction = cp.WindowHead.Compaction
			var err error
			s.routes, err = modelcall.Routes(s.d.cfg.Deployment, agentdef.Definition{
				Name: s.head.Spec.Agent, Models: cp.WindowHead.Models,
			})
			if s.setupErr == nil {
				s.setupErr = err
			}
		}
	}
	s.allowed = s.base
	if s.workspace == nil {
		s.allowed = slices.DeleteFunc(slices.Clone(s.base), s.workspaceTool)
	}
}

func (s *session) workspaceTool(name string) bool {
	if tool := s.mcpTool(name); tool != nil {
		return tool.Placement == event.PlacementExecutor
	}
	tool, ok := s.d.tools.Lookup(name)
	return ok && tool.Placement == event.PlacementExecutor
}

// windowWithdrawal carries a fork or rewind's tool limit across a compaction.
func windowWithdrawal(cp *event.Checkpoint) []string {
	if cp == nil {
		return nil
	}
	if keep, ok := reqctx.NewestToolList(cp.AfterItems, cp.WindowItems); ok {
		return keep
	}
	if cp.Rewind != nil && cp.WindowHead != nil {
		return reqctx.WindowToolNames(*cp.WindowHead, cp.AfterItems, cp.WindowItems)
	}
	return nil
}

// newWindowHead writes the whole declaration. Workspace changes only withdraw tools from the
// provider and from execution; they do not rewrite that declaration inside a window.
func (s *session) newWindowHead(keep []string) event.WindowHead {
	defined := s.def.Tools
	if !s.definitionLoaded {
		defined = []string{}
	}
	head := reqctx.WindowHead(s.reqHead, s.d.tools.Specs(s.d.tools.Allowed(defined, s.bound)))
	if s.extensionErr == nil && (s.setupErr == nil || (s.definitionLoaded && s.head.DefinitionDigest != "")) && s.d.mcp.windowHead != nil {
		head = s.d.mcp.windowHead(s, head, s.def.Tools)
	}
	declared := len(head.Tools)
	if fork := s.head.Spec.Fork; fork != nil && fork.Keep != nil {
		head.Tools = slices.DeleteFunc(head.Tools, func(t event.ToolSpec) bool { return !slices.Contains(fork.Keep, t.Name) })
	}
	if keep != nil {
		head.Tools = slices.DeleteFunc(head.Tools, func(t event.ToolSpec) bool { return !slices.Contains(keep, t.Name) })
	}
	if len(head.Tools) != declared {
		reqctx.SetWindowHeadDigest(&head)
	}
	head.Compaction = s.def.Compaction
	head.WorkspaceAtOpen = s.workspace != nil
	for _, t := range head.Tools {
		if t.MCP != nil && t.MCP.Placement == event.PlacementExecutor || t.MCP == nil && s.workspaceTool(t.Name) {
			head.WorkspaceTools = append(head.WorkspaceTools, t.Name)
		}
	}
	for _, r := range s.routes {
		head.Models = append(head.Models, r.Route.String())
	}
	return head
}
