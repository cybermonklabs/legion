package executor

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

func TestMCPStartUsesLiveRegistrationAndClaimedWorkspace(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec := mcpclient.ServerSpec{
		Name: "mcp", Type: mcpclient.TypeStdio, Command: "/bin/sh",
		Args: []string{"-c", "pwd -P > mcp-started"},
	}
	const call, tool = "stdio", "echo"
	run := Run{
		Session: r.sid, Epoch: r.epoch, Dir: r.work, Call: call,
		Name: mcpclient.ModelName(spec.Name, tool), MCP: &spec, MCPTool: tool,
		Meta: &mcpclient.Meta{Session: r.sid, CallID: call},
	}
	r.log.plan(t, r.sid, call)
	wrong := run
	wrong.Dir = t.TempDir()
	if err := r.e.Run(ctx, wrong); !errors.Is(err, ErrWorkspace) {
		t.Fatalf("MCP start in an unclaimed directory: %v, want ErrWorkspace", err)
	}
	if _, err := os.Stat(filepath.Join(wrong.Dir, "mcp-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the unclaimed directory's MCP marker was not absent: %v", err)
	}
	incarnation, err := r.log.RegisterExecutor(ctx, sessionlog.Executor{ID: r.e.cfg.ID, Workdir: r.work})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.e.Run(ctx, run); !errors.Is(err, ErrNotStarted) || !errors.Is(err, sessionlog.ErrWriter) {
		t.Fatalf("MCP start from a superseded registration: %v, want the log to refuse it", err)
	}
	if _, ok := r.log.started(t, r.sid, call); ok {
		t.Fatal("a refused MCP start was recorded")
	}
	if _, err := os.Stat(r.file("mcp-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused MCP start launched its server: %v", err)
	}
	r.e.BindRegistration(incarnation)
	if err := r.e.Run(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, ok := r.log.started(t, r.sid, call)
	if !ok || got.ExecutorID != r.e.cfg.ID || got.WorkspaceDir != r.work ||
		got.ExecutorIncarnation != incarnation.String() || got.PID != 0 || got.PGID != 0 || got.Namespace {
		t.Fatalf("MCP start tuple: %+v, found %v", got, ok)
	}
	// The shell exits after recording where it ran; it is not an MCP protocol peer.
	if result := r.result(call); result.Status != event.StatusError {
		t.Fatalf("MCP call without a protocol peer: %+v, want error", result)
	}
	if work, err := os.ReadFile(r.file("mcp-started")); err != nil || string(work) != r.work+"\n" {
		t.Fatalf("MCP subprocess ran from %q (%v), want %q", work, err, r.work)
	}
}

func TestMCPResultBoundsJSONRPCError(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("x", 200000)
	raw := []byte(`{"code":-32603,"message":"` + text + `"}`)
	result, chunks, err := MCPResult(event.AuthorExecutor, "call", mcpclient.Outcome{Status: mcpclient.StatusError, Raw: raw}, errors.New(text))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(result.Raw, raw) || !bytes.Equal(bytes.Join(chunks, nil), raw) {
		t.Fatal("the RPC error bytes did not survive chunking")
	}
	body, err := event.Decode[event.ToolResult](result.Body)
	if err != nil {
		t.Fatal(err)
	}
	if body.Status != event.StatusError || !body.Result.IsError || body.OutputRef == nil || body.OutputRef.To != len(chunks) {
		t.Fatalf("RPC error result did not retain its error and output reference: %+v", body)
	}
	p := result.OutputPreview
	if p == nil || len(p.Head) != HeadTail || len(p.Tail) != HeadTail || p.Omitted != len(text)-2*HeadTail {
		t.Fatal("the RPC error result did not bound its model-visible text")
	}
}
