package gateway

import (
	"context"
	"errors"
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/agentdef"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/event"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/modelcall"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/reqctx"
	"github.com/cybermonklabs/legion/packages/daemon/internal/agentsession/sessionlog"
)

func (c *conn) appendPrompt(ctx context.Context, sid uuid.UUID, actor event.Actor, in event.Input, opts sessionlog.AppendOpts) (int64, bool, error) {
	if c.g.checkPromptSize {
		err := c.g.promptSize(ctx, sid, in)
		var refusal *acp.RequestError
		switch {
		case errors.As(err, &refusal):
			opts.ValidateInput = func() error { return refusal }
		case err != nil:
			c.g.opts.Logger.Warn("gateway: prompt size not checked", "session", sid, "error", err)
		}
	}
	return c.appendRequest(ctx, sid, actor, event.KindInput, in, opts)
}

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
	def, err := agentdef.Parse(body)
	if err != nil {
		return err
	}
	routes, err := g.opts.Deployment.Resolve(def)
	if err != nil {
		return err
	}
	var largest int
	for _, route := range routes {
		window := g.opts.Deployment.Entry(route).ContextWindow
		if window == 0 {
			return nil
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
