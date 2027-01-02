package tools

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
)

func MCPSelector(server string) string { return mcpclient.ModelName(server, "") + "*" }

func MCPAllowed(selectors []string, server, name string) bool {
	return selectors == nil || slices.Contains(selectors, name) || slices.Contains(selectors, MCPSelector(server))
}
