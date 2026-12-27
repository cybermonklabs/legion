package gateway

import (
	"context"
	"fmt"

	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func (c *conn) NewSession(ctx context.Context, params acp.NewSessionRequest) (_ acp.NewSessionResponse, err error) {
	defer c.asRefusal(&err)
	actor, err := c.actorOf(params.Meta)
	if err != nil {
		return acp.NewSessionResponse{}, actorError("", actor, err)
	}
	for _, key := range []string{"toolUser", "tool_user", legionacp.Namespace + "/toolUser", legionacp.Namespace + "/tool_user"} {
		if _, ok := params.Meta[key]; ok {
			return acp.NewSessionResponse{}, invalidParams("the creating connection determines the tool user")
		}
	}
	if actor.Kind == event.ActorSession {
		return acp.NewSessionResponse{}, actorRefusal("", "forbidden", "a tool may create only a child session")
	}
	var create sessionlog.CreateOpts
	if c.g.opts.RequireToolUser {
		c.mu.Lock()
		create.ToolUser = c.toolUser
		c.mu.Unlock()
		if !c.g.opts.ToolUsers[create.ToolUser] {
			return acp.NewSessionResponse{}, actorRefusal("", "forbidden", "the verified caller has no listed tool user")
		}
	}
	if len(params.McpServers) > 0 {
		return acp.NewSessionResponse{}, invalidParams("this harness takes no MCP servers from the client yet")
	}
	var (
		spec       sessionlog.SessionSpec
		definition *legionacp.AgentDefinition
		workspace  *legionacp.WorkspaceRef
	)
	for key, v := range map[string]any{legionacp.KeyAgent: &spec.Agent, legionacp.KeyAgentDefinition: &definition, legionacp.KeyWorkspace: &workspace, legionacp.KeyTools: &spec.Tools, legionacp.KeyDeliveryID: &spec.Key} {
		if err := metaValue(params.Meta, key, v); err != nil {
			return acp.NewSessionResponse{}, err
		}
	}
	switch {
	case spec.Agent != "" && definition != nil:
		return acp.NewSessionResponse{}, invalidParams("session/new names both %s and %s; name an agent definition or carry one, not both", legionacp.KeyAgent, legionacp.KeyAgentDefinition)
	case definition != nil:
		if definition.Name == "" || definition.Body == "" {
			return acp.NewSessionResponse{}, invalidParams("%s needs a name and a body", legionacp.KeyAgentDefinition)
		}
		if _, err := agentdef.Parse([]byte(definition.Body)); err != nil {
			return acp.NewSessionResponse{}, invalidParams("%s: %v", legionacp.KeyAgentDefinition, err)
		}
		digest, err := c.g.log.PutAgentDefinition(ctx, definition.Name, []byte(definition.Body))
		if err != nil {
			return acp.NewSessionResponse{}, fmt.Errorf("store the agent definition: %w", err)
		}
		spec.Agent, spec.AgentDigest = definition.Name, digest
		spec.AgentOrigin = "embedded:" + definition.Name
	case spec.Agent == "":
		spec.Agent = c.g.opts.Agent
	}
	_, named := params.Meta[legionacp.KeyWorkspace]
	switch {
	case workspace != nil:
		spec.Workspace = &event.WorkspaceRef{ExecutorID: workspace.ExecutorID, Dir: workspace.Dir}
	case !named && params.Cwd != "" && c.g.opts.Executor != "":
		spec.Workspace = &event.WorkspaceRef{ExecutorID: c.g.opts.Executor, Dir: params.Cwd}
	}
	sid, err := c.g.log.CreateWithOpts(ctx, actor, spec, create)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	head, err := c.g.log.Head(ctx, sid)
	if err != nil {
		return acp.NewSessionResponse{}, logError(sid, err)
	}
	c.stream(sid, head.HeadSeq+1)
	return acp.NewSessionResponse{SessionId: acp.SessionId(sid.String())}, nil
}
