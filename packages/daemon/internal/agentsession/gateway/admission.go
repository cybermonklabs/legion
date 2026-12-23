package gateway

import (
	"context"
	"fmt"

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
			// A replay still gets its committed sequence. The log invokes this check only
			// after its permission, duplicate and session-state checks.
			opts.ValidateInput = func() error { return err }
		}
	}
	return c.appendRequest(ctx, sid, actor, event.KindInput, in, opts)
}

// promptSize compares the irreducible text with an empty window, not with the current history:
// compaction and fallback can make room for an input that does not fit the current request.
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
		if spec.AgentDigest == "" {
			if g.opts.Agents == nil {
				return fmt.Errorf("no definition reader for agent %q", spec.Agent)
			}
			body, _, err = g.opts.Agents(spec.Agent)
			if err != nil {
				return err
			}
		}
		def, err = agentdef.Parse(body)
		if err != nil {
			return err
		}
		system = (reqctx.Head{Role: def.Prompt, Rules: g.opts.Rules}).System()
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
		skills, err := agentdef.LoadSkills(g.opts.SkillDirs, def.Skills)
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

// An unlisted model is not proof that arbitrarily large input can fit. Give it a conservative
// admission window; deployments can declare a larger known window in the model table.
const unlistedContextWindow = 128_000
