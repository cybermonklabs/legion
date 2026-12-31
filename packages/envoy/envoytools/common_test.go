package envoytools_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agentsession/agentsessiontest"
	"github.com/sjawhar/envoy/agentsocket/agentsockettest"
	"github.com/sjawhar/envoy/envoyops/envoyopstest"
	"github.com/sjawhar/envoy/envoytools"
	"github.com/sjawhar/envoy/slackpost"
)

const (
	sessionA = agentsessiontest.SessionA
	sessionB = agentsessiontest.SessionB
	sessionC = agentsessiontest.SessionC
)

const posterVariable = "ENVOYTOOLS_TEST_POSTER"

func TestMain(m *testing.M) {
	if os.Getenv(posterVariable) == "1" {
		_ = slackpost.Serve(context.Background(), os.LookupEnv, "envoytools-test", os.Stdin, os.Stdout)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func connect(t *testing.T, options envoytools.Options) *mcp.ClientSession {
	t.Helper()
	server, err := envoytools.NewServer(options)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	return connectServer(t, server)
}

func connectServer(t *testing.T, server *mcp.Server) *mcp.ClientSession {
	t.Helper()
	serverEnd, clientEnd := mcp.NewInMemoryTransports()
	if _, err := server.Connect(t.Context(), serverEnd, nil); err != nil {
		t.Fatalf("server Connect: %v", err)
	}
	session, err := mcp.NewClient(&mcp.Implementation{Name: "envoytools-test", Version: "1"}, nil).Connect(t.Context(), clientEnd, nil)
	if err != nil {
		t.Fatalf("client Connect: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func open(t *testing.T, r *envoyopstest.Rig) *mcp.ClientSession {
	t.Helper()
	return connect(t, envoytools.Options{Config: r.Config()})
}

func call(t *testing.T, session *mcp.ClientSession, name string, args any) (string, bool) {
	t.Helper()
	if m, ok := args.(map[string]any); ok && m == nil {
		args = nil
	}
	result, err := session.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: protocol error %v", name, err)
	}
	if len(result.Content) != 1 {
		t.Fatalf("%s: %d content items, want one", name, len(result.Content))
	}
	item, ok := result.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s: content %T, want text", name, result.Content[0])
	}
	if result.StructuredContent != nil {
		t.Errorf("%s: structured content %v, want none", name, result.StructuredContent)
	}
	return item.Text, result.IsError
}

func succeed(t *testing.T, session *mcp.ClientSession, name string, args any) string {
	t.Helper()
	text, failed := call(t, session, name, args)
	if failed {
		t.Fatalf("%s failed: %s", name, text)
	}
	return text
}

func fail(t *testing.T, session *mcp.ClientSession, name string, args any) string {
	t.Helper()
	text, failed := call(t, session, name, args)
	if !failed {
		t.Fatalf("%s succeeded with %s, want an error result", name, text)
	}
	return text
}

func sameJSON(t *testing.T, what, got, want string) {
	t.Helper()
	var g, w any
	if err := json.Unmarshal([]byte(got), &g); err != nil {
		t.Fatalf("%s: %q is not JSON: %v", what, got, err)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		t.Fatalf("%s: the expected %q is not JSON: %v", what, want, err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	if !bytes.Equal(gb, wb) {
		t.Errorf("%s =\n%s\nwant\n%s", what, got, want)
	}
}

func decoded(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("%q: %v", raw, err)
	}
	return out
}

func socketSession(session, extra string) agentsockettest.Answer {
	return agentsockettest.Session(session, `,"title":"t","machine_id":"pod-3f","dir":"/work/src/legion","connected":true`+extra)
}

func settingsFile(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "envoy.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
