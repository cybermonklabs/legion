package executor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

type ListTools struct {
	Session   uuid.UUID              `json:"session"`
	Epoch     int64                  `json:"epoch"`
	Workspace string                 `json:"workspace"`
	Probe     bool                   `json:"probe,omitempty"`
	Servers   []mcpclient.ServerSpec `json:"servers"`
}

func (c *Client) ListTools(ctx context.Context, l ListTools) ([]mcpclient.ServerTools, error) {
	var out []mcpclient.ServerTools
	err := c.call(ctx, "/list-tools", l, &out)
	return out, err
}

func (c *keptClient) ListTools(ctx context.Context, l ListTools) ([]mcpclient.ServerTools, error) {
	out, err := c.client.ListTools(ctx, l)
	return out, c.invalidate(err)
}

func (e *Executor) ListTools(ctx context.Context, l ListTools) ([]mcpclient.ServerTools, error) {
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	if e.cfg.Logger.Enabled(ctx, slog.LevelDebug) {
		names := make([]string, 0, len(l.Servers))
		for _, spec := range l.Servers {
			names = append(names, spec.Name)
		}
		e.cfg.Logger.DebugContext(ctx, "executor MCP ListTools", "session", l.Session, "servers", names)
	}
	s := e.session(l.Session)
	err := e.checkIdentity()
	if err == nil {
		err = e.checkWorkdir(ctx, l.Session, l.Workspace)
	}
	if err == nil {
		err = e.observe(s, l.Session, l.Epoch)
	}
	s.unlock()
	if err != nil {
		return nil, err
	}
	for _, spec := range l.Servers {
		if !executorServer(spec) {
			return nil, fmt.Errorf("MCP server %q cannot run on the executor", spec.Name)
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	out := make([]mcpclient.ServerTools, 0, len(l.Servers))
	for _, spec := range l.Servers {
		key := mcpclient.ConnKey{Server: spec.Name, Workspace: l.Workspace}
		if l.Probe {
			key.Discovery = uuid.New()
		}
		listed := e.mcp.List(ctx, key, spec)
		if l.Probe {
			if err := e.mcp.Close(key); err != nil {
				return nil, fmt.Errorf("close MCP discovery for %q: %w", spec.Name, err)
			}
		}
		out = append(out, listed)
	}
	return out, nil
}

func executorServer(spec mcpclient.ServerSpec) bool {
	return spec.Type == mcpclient.TypeStdio && spec.Placement != hooks.PlacementDriver
}

// The caller holds the session command slot until the call is live in this executor.
func (e *Executor) runMCP(ctx context.Context, s *session, r Run, path string) error {
	e.cfg.Logger.DebugContext(ctx, "executor MCP Run", "session", r.Session, "server", r.MCP.Name, "tool", r.Name)
	if !executorServer(*r.MCP) || r.MCPTool == "" || mcpclient.ModelName(r.MCP.Name, r.MCPTool) != r.Name ||
		r.Meta == nil || r.Meta.Session != r.Session || r.Meta.CallID != r.Call {
		return fmt.Errorf("MCP command %q does not name an executor tool", r.Name)
	}
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		return err
	}
	e.wg.Add(1)
	e.mu.Unlock()
	queued := false
	defer func() {
		if !queued {
			e.wg.Done()
		}
	}()
	rec := &toolwrap.Record{State: toolwrap.StateStarting, Session: r.Session, Call: r.Call, Epoch: r.Epoch}
	if err := toolwrap.WriteRecord(path, rec); err != nil {
		return err
	}
	started, err := event.New(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: r.Call, ExecutorID: e.cfg.ID, WorkspaceDir: r.Dir, ExecutorIncarnation: e.incarnation,
	})
	if err == nil {
		started.Epoch = r.Epoch
		_, err = e.cfg.Log.Write(ctx, r.Session, r.Epoch, started)
	}
	if err != nil {
		_ = os.Remove(path)
		if errors.Is(err, sessionlog.ErrWriter) {
			return fmt.Errorf("%w: %w", ErrNotStarted, err)
		}
		return err
	}
	callCtx, cancel := context.WithCancel(e.ctx)
	if !r.TurnDeadline.IsZero() {
		var deadlineCancel context.CancelFunc
		callCtx, deadlineCancel = context.WithDeadline(callCtx, r.TurnDeadline)
		kill := cancel
		cancel = func() { deadlineCancel(); kill() }
	}
	if s.mcp == nil {
		s.mcp = make(map[string]context.CancelFunc)
	}
	s.mcp[r.Call] = cancel
	// Keep the session entry alive after Run unlocks, so Kill and Reconcile see this call.
	e.sessionEntry(r.Session)
	queued = true
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
	}
	go func() {
		defer e.wg.Done()
		defer s.release()
		if e.cfg.Activity != nil {
			defer e.cfg.Activity(-1)
		}
		defer cancel()
		out, err := e.mcp.Call(callCtx, mcpclient.ConnKey{Server: r.MCP.Name, Workspace: r.Dir}, *r.MCP, r.MCPTool, r.Args, *r.Meta)
		result, chunks, buildErr := MCPResult(event.AuthorExecutor, r.Call, out, err)
		if buildErr == nil {
			for start := 0; start < len(chunks) && buildErr == nil; start += chunkBatch {
				batch := make([]event.Event, 0, min(chunkBatch, len(chunks)-start))
				for n := start; n < min(start+chunkBatch, len(chunks)); n++ {
					ev, err := event.New(event.KindOutputChunk, event.AuthorExecutor, event.OutputChunk{CallID: r.Call, N: n})
					if err != nil {
						buildErr = err
						break
					}
					ev.Epoch, ev.Raw = r.Epoch, chunks[n]
					batch = append(batch, ev)
				}
				if buildErr == nil {
					buildErr = e.append(r.Session, batch...)
				}
			}
		}
		if buildErr == nil {
			result.Epoch = r.Epoch
			buildErr = e.append(r.Session, result)
		}
		if buildErr != nil && !errors.Is(buildErr, context.Canceled) {
			e.cfg.Logf("executor: MCP result %s: %v", r.Call, buildErr)
		}
		s.mu.Lock()
		delete(s.mcp, r.Call)
		_ = os.Remove(path)
		s.mu.Unlock()
	}()
	return nil
}

// MCPResult keeps the wire result in Raw and returns shared slices of it for oversized output.
// The log assigns the preview its actual sequence, since inputs can append during the call.
func MCPResult(author event.Author, call string, out mcpclient.Outcome, callErr error) (event.Event, [][]byte, error) {
	body := event.ToolResult{CallID: call, Status: event.ResultStatus(out.Status)}
	var ev event.Event
	var err error
	var chunks [][]byte
	switch {
	case out.Result == nil:
		text := callErr.Error()
		if len(text) > 2*HeadTail || len(out.Raw) > 2*HeadTail {
			output := out.Raw
			if len(output) == 0 {
				output = []byte(text)
			}
			chunks = mcpChunks(output)
			body.OutputRef = &event.OutputRef{To: len(chunks)}
			body.Result = event.TextResult("", true)
			ev, err = event.New(event.KindToolResult, author, body)
			ev.OutputPreview = mcpTextPreview([]mcp.Content{&mcp.TextContent{Text: text}})
		} else {
			body.Result = event.TextResult(text, true)
			ev, err = event.New(event.KindToolResult, author, body)
		}
	case len(out.Raw) <= 2*HeadTail:
		// Preserve MCP block members that the harness does not interpret, not just those in Content.
		ev, err = event.New(event.KindToolResult, author, struct {
			event.ToolResult
			Result json.RawMessage `json:"result"`
		}{body, out.Raw})
	default:
		chunks = mcpChunks(out.Raw)
		body.OutputRef = &event.OutputRef{To: len(chunks)}
		body.Result = event.TextResult("", out.Result.IsError)
		ev, err = event.New(event.KindToolResult, author, body)
		ev.OutputPreview = mcpTextPreview(out.Result.Content)
	}
	ev.Raw = out.Raw
	return ev, chunks, err
}

func mcpChunks(output []byte) [][]byte {
	chunks := make([][]byte, 0, (len(output)+ChunkSize-1)/ChunkSize)
	for part := range slices.Chunk(output, ChunkSize) {
		chunks = append(chunks, part)
	}
	return chunks
}

func mcpTextPreview(content []mcp.Content) *event.OutputPreview {
	var head, tail []string
	var headBytes, totalBytes, omitted int
	for _, block := range content {
		if text, ok := block.(*mcp.TextContent); ok {
			s := text.Text
			totalBytes += len(s)
			omitted += utf8.RuneCountInString(s)
			n := min(len(s), HeadTail-headBytes)
			for n > 0 && n < len(s) && !utf8.RuneStart(s[n]) {
				n--
			}
			if n > 0 {
				head = append(head, s[:n])
				omitted -= utf8.RuneCountInString(s[:n])
			}
			headBytes += n
			if n < len(s) && headBytes < HeadTail {
				// The first omitted rune did not fit. Later blocks do not belong to the prefix.
				headBytes = HeadTail
			}
		}
	}
	prefix := strings.Join(head, "")
	left := min(HeadTail, totalBytes-len(prefix))
	for i := len(content) - 1; i >= 0 && left > 0; i-- {
		text, ok := content[i].(*mcp.TextContent)
		if !ok {
			continue
		}
		s := text.Text
		start := max(0, len(s)-left)
		for start < len(s) && !utf8.RuneStart(s[start]) {
			start++
		}
		if start < len(s) {
			tail = append(tail, s[start:])
			omitted -= utf8.RuneCountInString(s[start:])
			left -= len(s) - start
		}
		if start > 0 {
			break
		}
	}
	slices.Reverse(tail)
	return &event.OutputPreview{Head: prefix, Tail: strings.Join(tail, ""), Omitted: omitted}
}
