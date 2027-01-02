package gateway

import (
	"context"
	"fmt"
	"slices"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/sjawhar/envoy/legionacp"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/reqctx"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) appendPrompt(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Input, opts sessionlog.AppendOpts) (int64, bool, error) {
	if c.g.checkPromptSize {
		if err := c.g.promptSize(ctx, sid, in); err != nil {
			opts.ValidateInput = func() error { return err }
		}
	}
	return c.appendRequest(ctx, sid, actor, event.KindInput, in, opts)
}

func (g *Gateway) promptSize(ctx context.Context, sid uuid.UUID, in event.Input) error {
	spec, body, policy, err := g.log.InputAgent(ctx, sid)
	if err != nil {
		return err
	}
	var def agentdef.Definition
	var system string
	if policy != nil && len(policy.Models) != 0 {
		def = agentdef.Definition{Name: spec.Agent, Models: policy.Models}
		system = policy.SystemPrompt
	} else {
		path := spec.AgentOrigin
		if spec.AgentDigest == "" {
			if g.opts.Agents == nil {
				return fmt.Errorf("no definition reader for agent %q", spec.Agent)
			}
			body, path, err = g.opts.Agents(spec.Agent)
			if err != nil {
				return err
			}
		}
		parse := agentdef.Parse
		if len(spec.AgentModels) != 0 {
			parse = agentdef.ParseBundleAgent
		}
		def, err = parse(body)
		if err != nil {
			return err
		}
		if !clientDefinition(spec) {
			def.Path = path
		}
		system = (reqctx.Head{Role: def.Prompt, Rules: g.opts.Rules}).System()
	}
	if len(spec.AgentModels) != 0 {
		def.Models = spec.AgentModels
	}
	routes, err := g.opts.Deployment.Resolve(def)
	if err != nil {
		return err
	}
	messages, err := modelcall.Messages(in.Items)
	if err != nil {
		return err
	}
	fits := func(system string) (bool, int, int) {
		var best, largest int
		for _, route := range routes {
			provider := g.opts.Deployment.Providers[route.Provider]
			entry := g.opts.Deployment.Entry(route)
			window := entry.ContextWindow
			if window == 0 {
				window = unlistedContextWindow
			}
			req := modelcall.Request{System: system, Input: messages}
			n := modelcall.AdmissionTokens(req, provider.API, entry)
			if best == 0 || n < best {
				best = n
			}
			largest = max(largest, window)
			if n <= window {
				return true, n, window
			}
		}
		return false, best, largest
	}
	ok, estimate, window := fits(system)
	if ok && len(def.Skills) > 0 {
		skills, err := g.inputSkills(def, spec)
		if err != nil {
			return fmt.Errorf("check prompt size: %w", err)
		}
		ok, estimate, window = fits((reqctx.Head{Role: def.Prompt, Rules: g.opts.Rules, Skills: skills}).System())
	}
	if ok {
		return nil
	}
	return acp.NewInvalidParams(legionacp.ErrorData{
		Code: legionacp.ErrPromptTooLarge, SessionID: sid.String(),
		Detail: fmt.Sprintf("no route can fit the prompt: smallest estimated input is %d tokens; largest window is %d", estimate, window),
	})
}

func (g *Gateway) inputSkills(def agentdef.Definition, spec sessionlog.SessionSpec) ([]agentdef.Skill, error) {
	var bundled []agentdef.Skill
	if g.opts.BundleSkills != nil && slices.ContainsFunc(def.Skills, func(name string) bool {
		return strings.Contains(name, ":")
	}) {
		workspace := ""
		if spec.Workspace != nil {
			workspace = spec.Workspace.Dir
		}
		var err error
		bundled, err = g.opts.BundleSkills(def, workspace, clientDefinition(spec))
		if err != nil {
			return nil, err
		}
	}
	return agentdef.LoadSkills(g.opts.SkillDirs, def.Skills, bundled...)
}

func clientDefinition(spec sessionlog.SessionSpec) bool {
	return spec.AgentDigest != "" && spec.HasClientDefinition()
}

const unlistedContextWindow = 128_000
