package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/mcp", Auth: authAny, Sight: sightOwn,
		Versions: onlyV2, Resource: "mcp", Kind: kindComputation,
		Description: "Serve a stateless Model Context Protocol request for a proven harness session or run. Tool calls require a committed start in that session's current lease epoch. Each write uses the tool call's idempotency key and the same authorization as its Dispatch route.",
		Handler:     s.serveMCP, Scope: scopeNoWrite, NoRequestKey: true, NoSession: true,
		Body:      requestBody{Kind: bodyJSON, Type: mcpEnvelope{}},
		BodyLimit: routeBodyLimit{Bytes: mcpByteLimit, TooLarge: errJSONTooLarge},
		Shape:     routeShape{Status: http.StatusOK, Response: mcpReplyEnvelope{}},
		NoCommand: "The harness calls this Model Context Protocol endpoint directly.",
	}
})

type mcpReplyEnvelope struct {
	JSONRPC string         `json:"jsonrpc"`
	ID      any            `json:"id"`
	Result  map[string]any `json:"result,omitempty"`
	Error   map[string]any `json:"error,omitempty"`
}
