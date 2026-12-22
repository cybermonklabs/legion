package gateway

import (
	"context"
	"errors"
	"fmt"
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
		err := c.g.promptSize(ctx, sid, in)
		var refusal *acp.RequestError
		switch {
		case errors.As(err, &refusal):
			// A retry returns its committed sequence even if the new body would be too large.
			opts.ValidateInput = func() error { return refusal }
		case err != nil:
			c.g.opts.Logger.Warn("gateway: prompt size not checked", "session", sid, "error", err)
		}
	}
	return c.appendRequest(ctx, sid, actor, event.KindInput, in, opts)
}

// promptSize compares the irreducible text with an empty window, not with the current history:
// compaction and fallback can make room for an input that does not fit the current request.
func (g *Gateway) promptSize(ctx context.Context, sid uuid.UUID, in event.Input) error {
	spec, body, err := g.log.InputAgent(ctx, sid)
	if err != nil {
		return err
	}
	if spec.AgentDigest == "" {
		if g.opts.Agents == nil {
			return fmt.Errorf("no definition reader for agent %q", spec.Agent)
		}
		body, _, err = g.opts.Agents(spec.Agent)
		if err != nil {
			return err
		}
	}
	parse := agentdef.Parse
	if len(spec.AgentModels) != 0 {
		parse = agentdef.ParseBundleAgent
	}
	def, err := parse(body)
	if err != nil {
		return err
	}
	if len(spec.AgentModels) != 0 {
		def.Models = spec.AgentModels
	}
	routes, err := g.opts.Deployment.Resolve(def)
	if err != nil {
		return err
	}
	var largest int
	for _, route := range routes {
		window := g.opts.Deployment.Entry(route).ContextWindow
		if window == 0 {
			return nil // This route could fit the prompt; we have no basis to refuse it.
		}
		largest = max(largest, window)
	}
	if largest == 0 {
		return nil
	}
	var text int
	for _, item := range in.Items {
		for _, part := range item.Content {
			if strings.TrimSpace(part.Text) != "" {
				text += modelcall.TextTokens(part.Text)
			}
		}
	}
	head := reqctx.Head{Role: def.Prompt, Rules: g.opts.Rules}
	fixed := modelcall.TextTokens(head.System())
	if text+fixed <= largest {
		if len(def.Skills) == 0 {
			return nil
		}
		head.Skills, err = agentdef.LoadSkills(g.opts.SkillDirs, def.Skills)
		if err != nil {
			return err
		}
		fixed = modelcall.TextTokens(head.System())
		if text+fixed <= largest {
			return nil
		}
	}
	return acp.NewInvalidParams(legionacp.ErrorData{
		Code: legionacp.ErrPromptTooLarge, SessionID: sid.String(),
		Detail: fmt.Sprintf("prompt text is about %d tokens and the system prompt about %d; the largest model window is %d tokens", text, fixed, largest),
	})
}
