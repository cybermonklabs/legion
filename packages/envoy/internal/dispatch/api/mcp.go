package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"runtime/debug"
	"time"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/internal/dispatch/answerstore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/legionacp"
)

const (
	mcpPath        = "/api/v2/mcp"
	mcpByteLimit   = 1 << 20
	mcpResultLimit = 32 << 10
	mcpCallLimit   = 60 * time.Second
)

type mcpCaller struct {
	resolvedCaller
	session       uuid.UUID
	run           *harnessRun
	deadline      time.Time
	turn          mcpTurn
	answerTarget  string
	answerAttempt int
}

type mcpCallerKey struct{}

type mcpEnvelope struct {
	JSONRPC string         `json:"jsonrpc" required:"true"`
	ID      any            `json:"id,omitempty"`
	Method  string         `json:"method" required:"true"`
	Params  map[string]any `json:"params,omitempty"`
}

type serverMCPState struct {
	mcpRoutes    *http.ServeMux
	mcpTransport *mcp.StreamableHTTPHandler
	mcpSlots     chan struct{}
}

func (s *server) mcpServer() *mcp.StreamableHTTPHandler {
	servers := make(map[string]*mcp.Server, 3)
	for _, kind := range []string{"session", "rewrite", "define"} {
		server := mcp.NewServer(&mcp.Implementation{Name: "dispatch", Version: "1"}, nil)
		servers[kind] = server
		for _, tool := range mcpTools(kind) {
			server.AddTool(tool, s.callMCPTool)
		}
	}
	return mcp.NewStreamableHTTPHandler(func(r *http.Request) *mcp.Server {
		caller := r.Context().Value(mcpCallerKey{}).(mcpCaller)
		if caller.run != nil {
			return servers[caller.run.Kind]
		}
		return servers["session"]
	}, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true, MaxRequestBodyBytes: mcpByteLimit})
}

func (s *server) serveMCP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), mcpCallLimit)
	defer cancel()
	r = r.WithContext(ctx)
	var caller mcpCaller
	caller.deadline, _ = ctx.Deadline()
	var err error
	kind, bearer := s.credentialOf(r)
	switch kind {
	case credentialRunGrant:
		if s.deps.Store == nil {
			s.writeHandlerError(w, r, errorf(apicode.DatabaseUnavailable, "database unavailable"))
			return
		}
		run, resolveErr := s.harnessRunForBearer(ctx, bearer)
		err = resolveErr
		if err == nil {
			caller.run = &run
			caller.actor, err = s.actorForGrant(ctx, run.Grant)
			caller.human = run.Grant.Kind == "signin"
		}
	case credentialBrokerToken:
		caller.actor, caller.human, err = s.optionalActor(r)
		if err == nil {
			if caller.actor.Credential != nil {
				caller.session, _ = uuid.Parse(caller.actor.Credential.Session)
			}
			if caller.session == uuid.Nil || !caller.actor.Proven {
				err = errorf(apicode.Unauthorized, "MCP requires a proven session credential")
			}
		}
	default:
		err = errorf(apicode.Unauthorized, "MCP requires a session credential or a harness run grant")
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if s.deps.HarnessReader == nil {
		s.writeHandlerError(w, r, errorf(apicode.DatabaseUnavailable, "the harness provenance database is not configured"))
		return
	}
	select {
	case s.mcpSlots <- struct{}{}:
		defer func() { <-s.mcpSlots }()
	case <-ctx.Done():
		http.Error(w, "MCP call timed out waiting for a slot", http.StatusGatewayTimeout)
		return
	}
	body := v2BodyBytes(r)
	message := v2Body[mcpEnvelope](r)
	if message.JSONRPC != "2.0" || message.Method == "" {
		http.Error(w, "expected one MCP JSON-RPC request", http.StatusBadRequest)
		return
	}
	if message.Method == "tools/call" {
		meta, _ := message.Params["_meta"].(map[string]any)
		call := mcpCallParams{Meta: meta}
		if status, err := s.mcpProvenance(ctx, &caller, call); err != nil {
			code := "UNAUTHORIZED"
			switch status {
			case http.StatusConflict:
				code = "STALE_HARNESS_CALL"
			case http.StatusForbidden:
				code = "REPLY_FORBIDDEN"
			case http.StatusServiceUnavailable:
				s.log().Warn("Dispatch could not read MCP provenance", "error", err)
				code, err = "HARNESS_READER_UNAVAILABLE", fmt.Errorf("Dispatch could not read harness call provenance")
			}
			WriteJSON(w, status, map[string]string{"code": code, "error": err.Error()})
			return
		}
		tool, _ := message.Params["name"].(string)
		if !caller.turn.allows(tool, message.Params["arguments"]) {
			WriteJSON(w, http.StatusForbidden, map[string]string{"code": "REPLY_FORBIDDEN", "error": "this harness turn does not authorize the tool or reply destination"})
			return
		}
		if tool == mcpAnswerTool {
			arguments, _ := message.Params["arguments"].(map[string]any)
			target, attempt, err := s.authorizeMCPReply(ctx, caller, arguments)
			if err != nil {
				if errors.Is(err, answerstore.ErrForbidden) {
					writeError(w, r, apicode.ReplyForbidden, "the harness session has no live grant for this reply")
				} else {
					s.writeHandlerError(w, r, err)
				}
				return
			}
			caller.answerTarget, caller.answerAttempt = target, attempt
		}
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	s.mcpTransport.ServeHTTP(w, r.WithContext(context.WithValue(ctx, mcpCallerKey{}, caller)))
}

func (s *server) callMCPTool(ctx context.Context, req *mcp.CallToolRequest) (result *mcp.CallToolResult, err error) {
	defer func() {
		if recover() != nil {
			s.log().Error("Dispatch recovered a panic in an MCP tool", "tool", req.Params.Name, "stack", string(debug.Stack()))
			result, err = mcpError("Dispatch could not run the tool"), nil
		}
	}()
	caller := ctx.Value(mcpCallerKey{}).(mcpCaller)
	callID, _ := req.Params.Meta[legionacp.KeyToolCallID].(string)
	ctx, cancel := context.WithDeadline(ctx, caller.deadline)
	defer cancel()
	return s.executeMCPTool(ctx, caller, req.Params.Name, callID, req.Params.Arguments), nil
}

func mcpError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}
