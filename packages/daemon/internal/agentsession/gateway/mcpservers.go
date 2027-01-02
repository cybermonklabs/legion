package gateway

import (
	acp "github.com/coder/acp-go-sdk"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
)

func clientMCPServers(servers []acp.McpServer) ([]mcpclient.ServerSpec, error) {
	specs, err := mcpclient.FromACP(servers)
	if err != nil {
		return nil, invalidParams("mcpServers: %v", err)
	}
	seen := make(map[string]struct{}, len(specs))
	for _, s := range specs {
		if _, ok := seen[s.Name]; ok {
			return nil, invalidParams("MCP server %q was supplied twice", s.Name)
		}
		seen[s.Name] = struct{}{}
	}
	return specs, nil
}

func refuseAttachMCP(servers []acp.McpServer) error {
	if len(servers) == 0 {
		return nil
	}
	return invalidParams("mcpServers cannot change on attach; set the servers when creating the session")
}
