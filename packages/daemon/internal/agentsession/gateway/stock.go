package gateway

import (
	"fmt"
	"strings"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
)

func (c *conn) defaultAgent() (string, error) {
	if c.g.opts.Agent == "" {
		return "", invalidParams("session/new names no agent: send %s or %s, or set harness.gateway.agent or --agent", legionacp.KeyAgent, legionacp.KeyAgentDefinition)
	}
	return c.g.opts.Agent, nil
}

func refuseClientServers(servers []acp.McpServer) error {
	if len(servers) == 0 {
		return nil
	}
	names := make([]string, 0, len(servers))
	for _, s := range servers {
		names = append(names, serverName(s))
	}
	return invalidParams("this harness runs no MCP server from the client: %s", strings.Join(names, ", "))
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
