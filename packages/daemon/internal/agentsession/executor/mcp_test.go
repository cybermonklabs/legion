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
)

// An MCP run and an MCP tool listing start a server only in the workspace that the session claims
// on this executor. Both refuse another directory before a server starts there.
func TestMCPRefusesUnclaimedWorkspace(t *testing.T) {
	r := newRig(t)
	ctx := t.Context()
	spec := mcpclient.ServerSpec{Name: "marker", Type: mcpclient.TypeStdio, Command: "/bin/sh", Args: []string{"-c", ": > mcp-started"}}
	unclaimed := t.TempDir()
	const call, tool = "mcp-unclaimed", "echo"
	r.log.plan(t, r.sid, call)
	run := Run{
		Session: r.sid, Epoch: r.epoch, Dir: unclaimed, Call: call,
		Name: mcpclient.ModelName(spec.Name, tool), MCP: &spec, MCPTool: tool,
		Meta: &mcpclient.Meta{Session: r.sid, CallID: call},
	}
	if err := r.e.Run(ctx, run); !errors.Is(err, ErrWorkspace) {
		t.Errorf("an MCP run in an unclaimed directory was not refused: %v", err)
	}
	list := ListTools{Session: r.sid, Epoch: r.epoch, Workspace: unclaimed, Servers: []mcpclient.ServerSpec{spec}}
	if _, err := r.e.ListTools(ctx, list); !errors.Is(err, ErrWorkspace) {
		t.Errorf("an MCP tool listing in an unclaimed directory was not refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(unclaimed, "mcp-started")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an MCP server started in the unclaimed directory: %v", err)
	}
	// The same listing in the claimed workspace starts the server, so the marker can show a start.
	list.Workspace = r.work
	if _, err := r.e.ListTools(ctx, list); err != nil {
		t.Fatalf("the MCP tool listing in the claimed workspace was refused: %v", err)
	}
	if _, err := os.Stat(r.file("mcp-started")); err != nil {
		t.Fatalf("the MCP server of the claimed workspace did not start: %v", err)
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
