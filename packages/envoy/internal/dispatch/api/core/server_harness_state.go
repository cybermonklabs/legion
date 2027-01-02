package core

import "net/http"

type ServerHarnessState struct {
	// HarnessRoutes serves the calls Dispatch's MCP server makes of its tools' routes: each read route
	// a tool reads and each run tool's row, behind the same layers as their mounts.
	HarnessRoutes *http.ServeMux `json:"-" dispatch:"private"`
}
