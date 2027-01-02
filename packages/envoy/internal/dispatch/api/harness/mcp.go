package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	// bodyLimit bounds one MCP request.
	bodyLimit = 1 << 20
	// callLimit bounds one MCP request with every route it calls.
	callLimit = 60 * time.Second
	// serverName is this server's name, the one MCP server a harness tool call may name to reach it.
	serverName = "dispatch"
)

// ServeMCP serves POST /api/v2/mcp: Dispatch's MCP server, stateless, one JSON-RPC message for each
// request, so any process of the deployment answers any call. Before the MCP SDK reads the message,
// each request is authenticated and authorized again from the start:
//
//   - its bearer is a harness run's (core.RunGrantBearerPrefix), the one bound bearer of an open run
//     whose feature's row still goes on (RunOfBearer), else 401;
//   - the run's grant still names its person (CallerOf), else 401 naming why;
//   - a tools/call names the run's own root session as both its session and its root in _meta, else
//     401, and the harness confirms its toolCallId (provenanceRefusal), else 409 STALE_HARNESS_CALL.
//
// The run's tools then call their routes as that person, through every layer of the route's mount
// (callRoute); a write carries an Idempotency-Key of its toolCallId (toolCallKey).
func (s *Server) ServeMCP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), callLimit)
	defer cancel()
	ctx = context.WithValue(ctx, core.MountKey{}, &core.Mount{Version: core.ApiV2, Name: http.MethodPost + " " + core.HarnessMCPPattern})
	r = r.WithContext(ctx)
	bearer, present := auth.BearerToken(r)
	if !present || !strings.HasPrefix(bearer, core.RunGrantBearerPrefix) {
		core.WriteError(w, r, apicode.Unauthorized, "POST /api/v2/mcp takes a harness run's bearer alone")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, bodyLimit))
	if err != nil {
		http.Error(w, "the MCP request was over 1 MiB, or was not read whole", http.StatusRequestEntityTooLarge)
		return
	}
	var message struct {
		JSONRPC string          `json:"jsonrpc"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &message) != nil || message.JSONRPC != "2.0" || message.Method == "" {
		http.Error(w, "POST /api/v2/mcp takes one JSON-RPC 2.0 message, and no batch", http.StatusBadRequest)
		return
	}
	run, err := s.RunOfBearer(ctx, bearer)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	caller, err := s.CallerOf(ctx, run)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	callID := ""
	if message.Method == "tools/call" {
		var params struct {
			Meta map[string]any `json:"_meta"`
		}
		_ = json.Unmarshal(message.Params, &params)
		callID, _ = params.Meta[legionacp.KeyToolCallID].(string)
		if code, refusal := s.provenanceRefusal(ctx, run, params.Meta, callID); refusal != "" {
			core.WriteError(w, r, code, refusal)
			return
		}
	}
	r.Body, r.ContentLength = io.NopCloser(bytes.NewReader(body)), int64(len(body))
	server := s.mcpServer(ctx, run, caller, callID)
	mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server },
		&mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true}).ServeHTTP(w, r)
}

// provenanceRefusal says why a tools/call may not run, or "" where it may: the call names the run's
// root session as its session and its root (else 401), and the deployment's ToolCallProvenance
// confirms that session committed a tool_started of callID at its live lease epoch, admitted to this
// server (else 409). With no source configured, every call is refused 409.
func (s *Server) provenanceRefusal(ctx context.Context, run Run, meta map[string]any, callID string) (apicode.Code, string) {
	if metaSession(meta, legionacp.KeySessionID) != run.Session || metaSession(meta, legionacp.KeyRootSessionID) != run.Session {
		return apicode.Unauthorized, "a harness run's bearer is its own root session's alone, and this call names another session"
	}
	if strings.TrimSpace(callID) == "" {
		return apicode.StaleHarnessCall, "the call names no toolCallId"
	}
	provenance := s.Deps.Provenance
	if provenance == nil {
		return apicode.StaleHarnessCall, "this deployment configures no source that confirms a harness tool call, so Dispatch runs none"
	}
	facts, err := provenance.Started(ctx, run.Session, callID)
	if err != nil {
		s.Log().Warn("dispatch: confirm a harness tool call", "run", run.ID, "error", err)
		return apicode.StaleHarnessCall, "the harness did not confirm the call"
	}
	if facts.Session != run.Session || facts.Root != run.Session || facts.ToolCallID != callID || facts.Server != serverName || !facts.LiveEpoch {
		return apicode.StaleHarnessCall, "the call is not one the run's session started at its live lease epoch"
	}
	return apicode.Code{}, ""
}

func metaSession(meta map[string]any, key string) uuid.UUID {
	value, _ := meta[key].(string)
	session, err := uuid.Parse(value)
	if err != nil {
		return uuid.Nil
	}
	return session
}

// mcpServer is the server of one request: the run's tools, each of which calls its route as caller.
func (s *Server) mcpServer(ctx context.Context, run Run, caller core.ResolvedCaller, callID string) *mcp.Server {
	server := mcp.NewServer(&mcp.Implementation{Name: serverName, Version: "1"}, nil)
	for _, tool := range tools(run) {
		name := tool.Name
		server.AddTool(tool, func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return s.callTool(ctx, run, caller, name, callID, request.Params.Arguments), nil
		})
	}
	return server
}

// callTool runs one tool of the run. A panic on the way is the tool's error, not the request's.
func (s *Server) callTool(ctx context.Context, run Run, caller core.ResolvedCaller, name, callID string, arguments json.RawMessage) (result *mcp.CallToolResult) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.Log().Error("dispatch: a harness run's tool panicked", "run", run.ID, "tool", name,
				"panic", fmt.Sprint(recovered), "stack", string(debug.Stack()))
			result = toolError("Dispatch could not run the tool")
		}
	}()
	if len(arguments) == 0 {
		arguments = json.RawMessage(`{}`)
	}
	var subject routeCall
	var pattern string
	switch name {
	case toolSubmitRewrite:
		subject, pattern = routeCall{method: http.MethodGet, path: strings.Replace(askReadPattern, "{id}", run.Ref, 1)}, submitRewritePattern
	case toolRecordDefinitions:
		subject, pattern = routeCall{method: http.MethodGet, path: strings.Replace(definitionReadPattern, "{id}", run.Ref, 1)}, recordDefinitionsPattern
	default:
		call, refusal := readCall(name, arguments)
		if refusal != "" {
			return toolError(refusal)
		}
		return s.callRoute(ctx, caller, call).result()
	}
	// The run's person still reads what the run writes, as the route that reads it to them says.
	if read := s.callRoute(ctx, caller, subject); read.status != http.StatusOK {
		return toolError("the person this run acts for no longer reads what it writes")
	}
	path := core.VersionPrefix(core.ApiV2) + strings.Replace(pattern, "{run}", run.ID.String(), 1)
	ctx = core.WithCallerStands(withRun(ctx, run), s.stands(run))
	return s.callRoute(ctx, caller, routeCall{method: http.MethodPost, path: path, body: arguments, key: toolCallKey(callID)}).result()
}

// toolCallKey is the Idempotency-Key of a run tool's call: mcp:<toolCallId>, or where that is no
// key Dispatch takes, the SHA-256 of the toolCallId. Each repeat of one call carries the same key.
func toolCallKey(callID string) string {
	if key := "mcp:" + callID; core.RequestKeyPattern.MatchString(key) {
		return key
	}
	digest := sha256.Sum256([]byte(callID))
	return "mcp-sha256:" + hex.EncodeToString(digest[:])
}
