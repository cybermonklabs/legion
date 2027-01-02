package app

import (
	"context"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoytools"
)

func TestHostToolServer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socket := agentsockettest.New(t)
	socket.Script(http.MethodGet, "/session", agentsockettest.Session("657d1151-c13d-4924-babb-6a3e4d2c814c", `,"connected":true`))
	socket.Script(http.MethodGet, "/inbox", agentsockettest.Answer{Status: 200, Body: `{"messages":[{"id":"recorded-message","text":"from the session inbox"}]}`})
	settings := map[string]string{"HOME": t.TempDir(), "ENVOY_URL": "http://127.0.0.1:1", "ENVOY_AGENT_SOCKET": "/replaced.sock"}
	lookup := func(key string) (string, bool) { value, ok := settings[key]; return value, ok }
	server, client := net.Pipe()
	defer server.Close()
	defer client.Close()
	serverDone := make(chan error, 1)
	go func() {
		serverDone <- serveTools(ctx, socket.Path, "1", lookup, Streams{In: server, Out: server})
	}()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "agent-host-test", Version: "1"}, nil).Connect(ctx, &mcp.IOTransport{Reader: client, Writer: client}, nil)
	if err != nil {
		t.Fatal(err)
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var want, got []string
	for _, tool := range envoytools.Tools() {
		want = append(want, tool.Name)
	}
	for _, tool := range listed.Tools {
		got = append(got, tool.Name)
	}
	slices.Sort(want)
	slices.Sort(got)
	if len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("tools/list = %q, want shared catalogue %q", got, want)
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "envoy_inbox", Arguments: map[string]any{"limit": 1}})
	if err != nil || result.IsError || len(result.Content) != 1 {
		t.Fatalf("tools/call envoy_inbox = %+v, %v", result, err)
	}
	text, ok := result.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, "recorded-message") {
		t.Fatalf("tools/call envoy_inbox returned %+v", result.Content[0])
	}
	if err := session.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-serverDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("server did not stop when the client closed")
	}
}
