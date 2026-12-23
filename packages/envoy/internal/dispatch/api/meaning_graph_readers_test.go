package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const meaningGraphReadersBootEnv = "DISPATCH_TEST_MEANING_GRAPH_READERS_BOOT"

type meaningGraphReadersBoot struct {
	Database  string
	NodeKind  string
	Graph     string
	LeavesOut bool
}

func TestNoMeaningGraphKindAdmitsAVisibilityItsGraphDoesNotLeaveOut(t *testing.T) {
	t.Parallel()
	if encoded := os.Getenv(meaningGraphReadersBootEnv); encoded != "" {
		var boot meaningGraphReadersBoot
		if err := json.Unmarshal([]byte(encoded), &boot); err != nil {
			t.Fatalf("decode the server boot's registry variation: %v", err)
		}
		runMeaningGraphReadersBoot(t, boot)
		return
	}

	database := storetest.Open(t)
	for _, row := range []struct {
		name, nodeKind, graph string
		leavesOut             bool
	}{
		{name: "the shipped registry"},
		{name: "author admitted for message", nodeKind: "message", graph: "message"},
		{name: "author admitted for comment", nodeKind: "comment", graph: "comment"},
		{name: "author admitted for document block", nodeKind: "block", graph: "document"},
		{name: "author admitted for comment block", nodeKind: "comment_block", graph: "comment"},
		{name: "author admitted for a kind no graph serves", nodeKind: "meaning_graph_readers_test"},
		{name: "author left out of the message graph", nodeKind: "message", graph: "message", leavesOut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			encoded, err := json.Marshal(meaningGraphReadersBoot{
				Database: database.Pool.Config().ConnString(),
				NodeKind: row.nodeKind, Graph: row.graph, LeavesOut: row.leavesOut,
			})
			if err != nil {
				t.Fatalf("encode the server boot's registry variation: %v", err)
			}
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], 3*time.Minute,
				"^TestNoMeaningGraphKindAdmitsAVisibilityItsGraphDoesNotLeaveOut$",
				meaningGraphReadersBootEnv+"="+string(encoded))
			if err != nil {
				t.Fatalf("server boot with %s: %v\nstdout:\n%s\nstderr:\n%s", row.name, err, stdout, stderr)
			}
			t.Logf("server boot with %s:\n%s", row.name, stdout)
		})
	}
}

func runMeaningGraphReadersBoot(t *testing.T, boot meaningGraphReadersBoot) {
	t.Helper()
	database, err := store.Open(t.Context(), boot.Database)
	if err != nil {
		t.Fatalf("open the boot fixture's database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	// Admission is fixed for a process's life, so each variation starts in a separate process.
	if boot.NodeKind != "" {
		graphstore.AdmitAuthorOnly(boot.NodeKind)
	}
	if boot.LeavesOut {
		graphs := slices.Clone(store.MeaningGraphKinds)
		for index := range graphs {
			if graphs[index].Key == boot.Graph {
				graphs[index].LeavesOut = []string{graphstore.VisibilityAuthor}
			}
		}
		store.MeaningGraphKinds = graphs
	}
	deps, err := NewDeps(withDocumentService(t, DepsInput{
		Store: database, Identity: headerIdentity(database), ServerURL: testServerURL,
		AgentTokens: sharedAgentTokens(t, "agent-token"), Logger: testServerLogger(t),
	}))
	if err != nil {
		t.Fatalf("build the server's dependencies: %v", err)
	}
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	mux := http.NewServeMux()
	var background Background
	refused := func() (refusal any) {
		defer func() { refusal = recover() }()
		background = Register(mux, lifetime, deps)
		return nil
	}()
	if refused == nil {
		testcleanup.Add(t, func() {
			stop()
			background.Wait()
		})
	}
	if boot.Graph != "" && !boot.LeavesOut {
		refusal, ok := refused.(string)
		if !ok || !strings.Contains(refusal, boot.Graph+" graph:") ||
			!strings.Contains(refusal, boot.NodeKind+" at "+graphstore.VisibilityAuthor) {
			t.Fatalf("server startup with author admitted for %s refused with %v, want a refusal naming the %s graph, %s and author",
				boot.NodeKind, refused, boot.Graph, boot.NodeKind)
		}
		t.Logf("server startup refused: %s", refusal)
		return
	}
	if refused != nil {
		t.Fatalf("server startup with author admitted for %q and graph leave-out %t refused: %v", boot.NodeKind, boot.LeavesOut, refused)
	}
	started := httptest.NewServer(mux)
	testcleanup.Add(t, started.Close)
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, started.URL+"/api/v1/projects", nil)
	if err != nil {
		t.Fatalf("make the started server's request: %v", err)
	}
	request.Header.Set("X-Dispatch-User", "alice")
	response, err := started.Client().Do(request)
	if err != nil {
		t.Fatalf("read projects from the started server: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the started server's answer: %v", err)
	}
	if response.StatusCode != http.StatusOK {
		t.Fatalf("the started server's project list answered %d: %s", response.StatusCode, body)
	}
	var projects []model.Project
	if err := json.Unmarshal(body, &projects); err != nil {
		t.Fatalf("decode the started server's project list: %v: %s", err, body)
	}
	t.Logf("server startup served GET /api/v1/projects: %d %s", response.StatusCode, body)
}
