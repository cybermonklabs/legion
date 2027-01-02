package driver

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

type hookPoints struct {
	beforeTool  func(*session, event.ToolPlanned) (handled bool, err error)
	beforeModel func(*session, core.CallModel) error
	index       func(*session, event.Event)
	beforeFeed  func(*session, event.Event) error
	translate   func(*session, event.Event, core.Event) (core.Event, error)
}

type mcpPoints struct {
	windowHead func(*session, event.WindowHead, []string) event.WindowHead
	plan       func(*session, event.Item) (event.ToolPlanned, bool)
	run        func(*session, event.ToolPlanned) (handled bool, err error)
}

// The extension implementations install their dispatch at package initialization. The driver
// refuses configured work if the executable does not have its handler.
var registeredHooks hookPoints
var registeredMCP mcpPoints

func (s *session) checkExtensionHandlers() error {
	if len(s.extensionServers) != 0 && (s.d.mcpManager == nil || s.d.mcp.windowHead == nil || s.d.mcp.plan == nil || s.d.mcp.run == nil) {
		return fmt.Errorf("the MCP server %q is configured, but this driver has no MCP handler", s.extensionServers[0].Name)
	}
	for _, h := range s.extensionHooks {
		switch h.Event {
		case hooks.SessionStart, hooks.SubagentStart:
			if s.d.hooks.beforeModel != nil {
				continue
			}
		case hooks.Stop:
			if s.d.hooks.beforeFeed != nil && s.d.hooks.translate != nil {
				continue
			}
		default:
			continue // Tool hooks are checked against each call so the model reads the refusal.
		}
		return fmt.Errorf("the %s hook %s is configured, but this driver has no handler for it", h.Event, h.ID)
	}
	return nil
}

func (s *session) missingToolHook(plan event.ToolPlanned) string {
	for _, point := range []struct {
		kind   hooks.Event
		absent bool
	}{
		{hooks.PreToolUse, s.d.hooks.beforeTool == nil},
		{hooks.PostToolUse, s.d.hooks.beforeFeed == nil},
	} {
		if point.absent {
			if matched := hooks.Match(s.extensionHooks, point.kind, plan.Name); len(matched) != 0 {
				return fmt.Sprintf("The %s hook %s is configured, but this driver has no handler for it.", point.kind, matched[0].ID)
			}
		}
	}
	return ""
}

func (s *session) loadInheritedHooks(loaded sessionlog.Snapshot) error {
	if s.head.Spec.Parent == nil || s.head.HeadSeq == 0 {
		return nil
	}
	start := int64(1)
	if fork := s.head.Spec.Fork; fork != nil {
		start = fork.Seq + 1
	}
	first := loaded.Tail
	if len(first) == 0 || first[0].Seq != start {
		var err error
		first, err = s.log().Range(s.ctx(), s.id, start, start)
		if err != nil {
			return fmt.Errorf("read the child's first event: %w", err)
		}
		if len(first) == 0 {
			return fmt.Errorf("child %s is missing its first event", s.id)
		}
	}
	var raw json.RawMessage
	switch first[0].Kind {
	case event.KindInput:
		task, err := event.Decode[event.Input](first[0].Body)
		if err != nil {
			return err
		}
		raw = task.InheritedHooks
	case event.KindCheckpoint:
		open, err := event.Decode[event.Checkpoint](first[0].Body)
		if err != nil {
			return err
		}
		if s.head.Spec.Fork != nil && open.Method == event.MethodFork {
			raw = open.InheritedHooks
		}
	}
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &s.inheritedHooks); err != nil {
			return fmt.Errorf("decode the child's inherited hooks: %w", err)
		}
	}
	return nil
}

func (s *session) childHooks() (json.RawMessage, error) {
	var inherited []hooks.Spec
	for _, h := range s.extensionHooks {
		switch h.Source.Kind {
		case hooks.SourceDefinition:
			h.Source.Kind, h.Source.Name = inheritedHookSource, s.id.String()
		case hooks.SourceBundle:
			h.Source.Kind = inheritedHookSource
		case inheritedHookSource:
		default:
			continue
		}
		inherited = append(inherited, h)
	}
	if len(inherited) == 0 {
		return nil, nil
	}
	return json.Marshal(inherited)
}

func (s *session) resolveExtensions() error {
	workspace := ""
	if s.workspace != nil {
		workspace = s.workspace.Dir
	}
	resolved, err := bundle.Resolve(s.def, s.head.Spec.HasClientDefinition(), s.d.cfg.Extensions, s.d.cfg.Bundles, workspace)
	if err != nil {
		s.extensionHooks, s.extensionServers = nil, nil
		s.bundleSkills, s.bundleAgents = nil, nil
		return err
	}
	s.extensionHooks = resolved.Hooks
	for _, inherited := range s.inheritedHooks {
		// If the child selected the same bundle, run an identical handler only once.
		// Keep a captured restriction when the installed handler has changed.
		local := inherited
		local.Source.Kind = hooks.SourceBundle
		if !slices.ContainsFunc(resolved.Hooks, func(h hooks.Spec) bool {
			return h.Source.Kind == hooks.SourceBundle && h.ID == local.ID && reflect.DeepEqual(h, local)
		}) {
			s.extensionHooks = append(s.extensionHooks, inherited)
		}
	}
	s.extensionServers = resolved.MCPServers
	s.bundleSkills, s.bundleAgents = resolved.Skills, resolved.Agents
	if err := s.addClientMCPServers(); err != nil {
		return err
	}
	return s.checkExtensionHandlers()
}

func bundledAgent(agents []agentdef.Definition, name string) (agentdef.Definition, bool) {
	for _, def := range agents {
		if def.Name == name {
			return def, true
		}
	}
	return agentdef.Definition{}, false
}
