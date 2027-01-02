package gateway

import (
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

func (c *conn) defaultAgent() (string, error) {
	if c.g.opts.Agent == "" {
		return "", invalidParams("session/new names no agent: send %s or %s, or give the harness a default agent with harness.gateway.default_agent or --agent", legionacp.KeyAgent, legionacp.KeyAgentDefinition)
	}
	return c.g.opts.Agent, nil
}

// ownActor is the connection's own caller. session/list and session/resume take no
// legionacp.KeyActingFor: a relay that may act for a person still names the session it speaks
// about, and these two methods would instead let it read and open what it never saw.
func (c *conn) ownActor(meta acp.Meta, method string) (event.Actor, error) {
	if _, relayed := meta[legionacp.KeyActingFor]; relayed {
		return event.Actor{}, invalidParams("%s takes no %s: send it on the connection of the person who reads these sessions", method, legionacp.KeyActingFor)
	}
	return c.actorOf(meta)
}

func refuseClientServers(servers []acp.McpServer) error {
	if len(servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, serverName(s))
	}
	return invalidParams("this harness runs the MCP servers its own configuration names, none from the client: remove %s", strings.Join(names, ", "))
}

func serverName(s acp.McpServer) string {
	switch {
	case s.Stdio != nil:
		return fmt.Sprintf("stdio server %q", s.Stdio.Name)
	case s.Http != nil:
		return fmt.Sprintf("http server %q", s.Http.Name)
	case s.Sse != nil:
		return fmt.Sprintf("sse server %q", s.Sse.Name)
	case s.Acp != nil:
		return fmt.Sprintf("acp server %q", s.Acp.Name)
	}
	return "an unnamed server"
}

func childRefusal(method string, sid, parent uuid.UUID) error {
	return invalidParams("%s: session %s is a subagent of session %s; only a root session opens", method, sid, parent)
}

func (g *Gateway) workspaceDir(dir string) error {
	if g.opts.DirectoryExists == nil {
		return nil
	}
	exists, err := g.opts.DirectoryExists(dir)
	if err != nil {
		return invalidParams("session/new cwd %q: %v", dir, err)
	}
	if !exists {
		return invalidParams("session/new cwd %q is no directory of executor %q", dir, g.opts.Executor)
	}
	return nil
}
