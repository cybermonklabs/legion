package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/dispatch/toolspec"
)

var mcpSessionTools = []string{
	"dispatch_read", "dispatch_doc_read", "dispatch_search", "dispatch_related", "dispatch_issues", "dispatch_projects", "dispatch_priorities", "dispatch_open_asks",
	"dispatch_answers", "dispatch_whoami", "dispatch_limits", "dispatch_handoff_read", "dispatch_steps", "dispatch_plans", "dispatch_results", "dispatch_inbox",
	"dispatch_comment", "dispatch_message", "dispatch_send_to_agent", "dispatch_resolve_comment",
}

var mcpWriteNames = []string{"dispatch_comment", "dispatch_message", "dispatch_send_to_agent", "dispatch_resolve_comment"}
var mcpWriteRoutes = goingtools.WritesV2()

func mcpTools(kind string) []*mcp.Tool {
	names := mcpSessionTools
	if kind != "session" {
		names = []string{"dispatch_read", "dispatch_search"}
	}
	tools := make([]*mcp.Tool, 0, len(names)+1)
	for _, name := range names {
		spec, ok := mcpToolSpec(name)
		if !ok {
			panic("MCP tool is missing from the Dispatch catalogue: " + name)
		}
		tools = append(tools, &mcp.Tool{Name: name, Description: spec.Description, InputSchema: spec.InputSchema})
	}
	if kind == "session" {
		tools = append(tools, mcpAnswerToolSpec)
	} else {
		tools = append(tools, mcpResultTool(kind))
	}
	return tools
}

func mcpToolSpec(name string) (toolspec.DispatchTool, bool) {
	for _, spec := range toolspec.DispatchTools {
		if spec.Name == name {
			return spec, true
		}
	}
	return toolspec.DispatchTool{}, false
}

func mcpRouteAllowed(method, pattern string) bool {
	if method == http.MethodGet && slices.Contains(mcpReadPatterns, pattern) {
		return true
	}
	if method == http.MethodPost && answerCallbackRoute(pattern) != "" {
		return strings.HasPrefix(pattern, "/api/v2/")
	}
	if method == http.MethodPost && pattern == mcpRelatedPattern {
		return true
	}
	for _, name := range mcpWriteNames {
		for _, route := range mcpWriteRoutes[name] {
			if method == route.Method && pattern == route.Pattern {
				return true
			}
		}
	}
	return false
}

type mcpRouteCall struct {
	method string
	path   string
	body   []byte
	writes bool
}

func (s *server) executeMCPTool(ctx context.Context, caller mcpCaller, name, callID string, raw json.RawMessage) *mcp.CallToolResult {
	ctx = context.WithValue(ctx, resolvedCallerKey{}, caller.resolvedCaller)
	ctx = context.WithValue(ctx, mcpCallerKey{}, caller)
	var call mcpRouteCall
	var err error
	switch name {
	case mcpAnswerTool:
		call, err = s.mcpReplyCall(caller, raw)
	case "submit_rewrite", "record_definitions":
		if caller.run == nil || name != mcpResultTool(caller.run.Kind).Name {
			return mcpError("the run does not grant this tool")
		}
		call = mcpRouteCall{http.MethodPost, "/api/v2/mcp-internal/" + caller.run.ID.String() + "/" + name, raw, true}
	default:
		spec, ok := mcpToolSpec(name)
		if !ok || !slices.Contains(mcpSessionTools, name) || caller.run != nil && name != "dispatch_read" && name != "dispatch_search" {
			return mcpError("the credential does not grant this tool")
		}
		args := map[string]any{}
		if len(raw) != 0 && (json.Unmarshal(raw, &args) != nil || args == nil) {
			return mcpError("tool arguments must be a JSON object")
		}
		if reason := checkGoingArguments(spec.Arguments, args); reason != "" {
			return mcpError(reason)
		}
		if slices.Contains(mcpWriteNames, name) {
			call, err = s.mcpWriteCall(ctx, name, args)
		} else {
			call, err = s.mcpReadCall(ctx, caller, name, args)
		}
	}
	if err != nil {
		return mcpError(err.Error())
	}
	answer, err := s.performMCPRoute(ctx, call, callID)
	if err != nil {
		return mcpError(err.Error())
	}
	return answer.result()
}

func (s *server) performMCPRoute(ctx context.Context, call mcpRouteCall, callID string) (*mcpRouteAnswer, error) {
	req, err := http.NewRequestWithContext(ctx, call.method, call.path, bytes.NewReader(call.body))
	if err != nil {
		return nil, errors.New("invalid Dispatch route arguments")
	}
	if len(call.body) != 0 {
		req.Header.Set("Content-Type", "application/json")
	}
	if call.writes {
		if strings.TrimSpace(callID) == "" {
			return nil, errors.New("a Dispatch write needs its harness tool call id")
		}
		req.Header.Set(contracts.IdempotencyKeyHeader, "mcp:"+callID)
	}
	out := &mcpRouteAnswer{header: make(http.Header)}
	s.mcpRoutes.ServeHTTP(out, req)
	return out, nil
}

func (s *server) mcpWriteCall(ctx context.Context, name string, args map[string]any) (mcpRouteCall, error) {
	if err := s.prepareMCPWrite(ctx, name, args); err != nil {
		return mcpRouteCall{}, err
	}
	for _, route := range mcpWriteRoutes[name] {
		path := route.Pattern
		for placeholder, argument := range route.Path {
			if value := mcpString(args, argument); value != "" {
				path = strings.ReplaceAll(path, "{"+placeholder+"}", url.PathEscape(value))
			}
		}
		if strings.Contains(path, "{") {
			continue
		}
		body := make(map[string]any, len(args)+len(route.Body))
		for k, v := range args {
			body[k] = v
		}
		for _, key := range route.Path {
			delete(body, key)
		}
		for k, v := range route.Body {
			body[k] = v
		}
		if name == "dispatch_comment" {
			delete(body, "project")
			if ask, ok := body["reply_to_ask"]; ok {
				body["ask_id"] = ask
				delete(body, "reply_to_ask")
			}
		}
		encoded, err := json.Marshal(body)
		return mcpRouteCall{route.Method, path, encoded, true}, err
	}
	return mcpRouteCall{}, errors.New("the arguments do not name a Dispatch write target")
}

func (s *server) prepareMCPWrite(ctx context.Context, name string, args map[string]any) error {
	if images, _ := args["images"].([]any); len(images) != 0 {
		return errors.New("a harness does not upload local files; cite an existing Dispatch artifact in body")
	}
	delete(args, "images")
	if name == "dispatch_comment" {
		if raw := mcpString(args, "ref"); raw != "" {
			ref, ok := text.ParseRef(raw, s.deps.Origins)
			if !ok || (ref.Kind != "issue" && ref.Kind != "artifact") || mcpString(args, "issue") != "" || mcpString(args, "project") != "" || mcpString(args, "artifact") != "" {
				return errors.New("name one issue or document target")
			}
			args["issue"], args["project"] = ref.IssueKey, ref.Project
			if ref.Kind == "artifact" {
				args["artifact"] = ref.ID
			}
		}
		delete(args, "ref")
		if mcpString(args, "reply_to") != "" && mcpString(args, "reply_to_ask") != "" {
			return errors.New("name a comment or an ask to reply to, not both")
		}
		if mcpString(args, "turn") != "" && mcpString(args, "reply_to_ask") == "" {
			return errors.New("turn needs a reply to an ask")
		}
	}
	for _, m := range []struct{ field, kind, block string }{
		{"reply_to", "comment", "reply_to_block"},
		{"reply_to_ask", "ask", "reply_to_block"},
		{"in_reply_to", "message", "in_reply_to_block"},
	} {
		raw := mcpString(args, m.field)
		if raw == "" || !strings.Contains(raw, "://") {
			continue
		}
		ref, ok := text.ParseRef(raw, s.deps.Origins)
		if !ok || ref.Kind != m.kind || ref.ID == "" {
			return fmt.Errorf("invalid %s reference", m.kind)
		}
		if issue := mcpString(args, "issue"); issue != "" && ref.IssueKey != "" && ref.IssueKey != issue {
			return errors.New("the reply target is on another issue")
		}
		if name == "dispatch_message" && ref.IssueKey != "" {
			args["issue"] = ref.IssueKey
		}
		args[m.field] = ref.ID
		if ref.Block != "" {
			args[m.block] = ref.Block
		}
	}
	issue, project := mcpString(args, "issue"), mcpString(args, "project")
	if issue != "" {
		var err error
		issue, err = s.mcpResolveIssue(ctx, issue, "")
		if err != nil {
			return err
		}
		args["issue"] = issue
	} else {
		delete(args, "issue")
	}
	if name != "dispatch_comment" {
		return nil
	}
	if (issue == "") == (project == "") {
		return errors.New("name one issue or project document")
	}
	artifact := mcpString(args, "artifact")
	if project != "" && artifact == "" {
		return errors.New("name the project's document")
	}
	if artifact != "" {
		owner := "/api/v1/issues/" + url.PathEscape(issue)
		if project != "" {
			owner = "/api/v1/projects/" + url.PathEscape(project)
		}
		var document struct {
			ID string `json:"id"`
		}
		if err := s.readMCPJSON(ctx, mcpGET(owner+"/artifacts/"+url.PathEscape(artifact), nil), &document); err != nil {
			return err
		}
		if document.ID == "" {
			return errors.New("the Dispatch document has no id")
		}
		if quote, ok := args["quote"]; ok {
			anchor := map[string]any{"artifact": document.ID, "quote": quote}
			if occ, ok := args["occurrence"]; ok {
				anchor["occurrence"] = occ
			}
			args["anchor"] = anchor
			delete(args, "quote")
			delete(args, "occurrence")
		}
		if project != "" {
			args["artifact"] = document.ID
		} else {
			delete(args, "artifact")
		}
	}
	if mentions, ok := args["mentions"].([]any); ok {
		targets := make([]map[string]any, 0, len(mentions))
		for _, target := range mentions {
			targets = append(targets, map[string]any{"target": target})
		}
		args["mentions"] = targets
	}
	return nil
}

func mcpString(args map[string]any, key string) string {
	value, _ := args[key].(string)
	return value
}

type mcpRouteAnswer struct {
	header       http.Header
	body         bytes.Buffer
	status, size int
}

func (w *mcpRouteAnswer) Header() http.Header { return w.header }
func (w *mcpRouteAnswer) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}
func (w *mcpRouteAnswer) Write(p []byte) (int, error) {
	w.WriteHeader(http.StatusOK)
	w.size += len(p)
	if remaining := mcpByteLimit - w.body.Len(); remaining > 0 {
		_, _ = w.body.Write(p[:min(remaining, len(p))])
	}
	return len(p), nil
}
func (w *mcpRouteAnswer) result() *mcp.CallToolResult {
	body := w.body.Bytes()
	cut := len(body) > mcpResultLimit || w.size > len(body)
	if cut {
		body = body[:min(len(body), mcpResultLimit)]
		for !utf8.Valid(body) && len(body) > 0 && len(body) > mcpResultLimit-utf8.UTFMax {
			body = body[:len(body)-1]
		}
	}
	text := strings.ToValidUTF8(string(body), "\uFFFD")
	if cut {
		text += fmt.Sprintf("\n[Dispatch returned %d bytes; this tool shows at most %d. Request a smaller page to read more.]", w.size, mcpResultLimit)
	}
	if text == "" {
		text = fmt.Sprintf("HTTP %d", w.status)
	}
	result := &mcp.CallToolResult{IsError: w.status < 200 || w.status >= 300, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	if replay := w.header.Get(contracts.IdempotencyReplayedHeader); replay != "" {
		result.Meta = mcp.Meta{contracts.IdempotencyReplayedHeader: replay}
	}
	return result
}
