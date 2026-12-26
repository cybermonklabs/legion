package daemon

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// documentBoard is a Dispatch that serves the routes a message row with a document calls: it
// files an upload under the document of the upload's name when the issue holds one, as Dispatch's
// upload does, and answers a repeat under a key it took from the answer it kept, as Dispatch's
// keyed layer does.
type documentBoard struct {
	mu        sync.Mutex
	requests  []string
	keys      []string
	documents map[string][]string
	answers   map[string][]byte
	postFails int
	posted    []string
}

func (b *documentBoard) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.requests = append(b.requests, r.Method+" "+r.URL.Path)
	key := r.Header.Get(dispatch.IdempotencyKeyHeader)
	if key != "" {
		w.Header().Set(dispatch.IdempotencyKeyHeader, key)
	}
	w.Header().Set("Content-Type", "application/json")
	switch {
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/events"):
		_, _ = w.Write([]byte("[]"))
	case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/artifacts"):
		listed := []map[string]any{}
		for _, slug := range slices.Sorted(maps.Keys(b.documents)) {
			versions := []map[string]any{}
			for number := range b.documents[slug] {
				versions = append(versions, map[string]any{"number": number + 1})
			}
			listed = append(listed, map[string]any{"id": "doc-" + slug, "slug": slug, "kind": "doc", "versions": versions})
		}
		_ = json.NewEncoder(w).Encode(listed)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/artifacts"):
		b.keys = append(b.keys, key)
		if answer, kept := b.answers[key]; kept && key != "" {
			w.Header().Set(dispatch.IdempotencyReplayedHeader, "?1")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write(answer)
			return
		}
		var upload struct {
			Name    string `json:"name"`
			Content string `json:"content"`
		}
		if err := json.NewDecoder(r.Body).Decode(&upload); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"INVALID_JSON","error":"` + err.Error() + `"}`))
			return
		}
		b.documents[upload.Name] = append(b.documents[upload.Name], upload.Content)
		answer, _ := json.Marshal(map[string]any{
			"artifact": map[string]any{"id": "doc-" + upload.Name, "slug": upload.Name},
			"version":  map[string]any{"number": len(b.documents[upload.Name])},
		})
		if key != "" {
			b.answers[key] = answer
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write(answer)
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/comments"):
		if b.postFails > 0 {
			b.postFails--
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"code":"UNAVAILABLE","error":"Dispatch is down"}`))
			return
		}
		var post struct {
			Body string `json:"body"`
		}
		_ = json.NewDecoder(r.Body).Decode(&post)
		b.posted = append(b.posted, post.Body)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":"comment-1"}`))
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"NOT_FOUND","error":"no route for ` + r.Method + ` ` + r.URL.Path + `"}`))
	}
}

func TestAMessagesDocumentIsUploadedUnderItsRowsKeyWithoutListingTheIssuesDocuments(t *testing.T) {
	t.Parallel()
	row, document := rescueListRow(t)
	board := &documentBoard{
		documents: map[string][]string{document.Name: {"An earlier list.\n"}},
		answers:   map[string][]byte{},
		postFails: 1,
	}
	server := httptest.NewServer(board)
	t.Cleanup(server.Close)
	runner := &outbox{dispatchProject: "LEGION", dispatch: dispatch.New(server.URL, api.DaemonAPIVersion(), http.DefaultTransport),
		log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

	if err := runner.execute(context.Background(), row); err == nil {
		t.Fatal("the first run, whose comment Dispatch refused 503, settled; want it left to run again")
	}
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the row's second run: %v", err)
	}

	board.mu.Lock()
	defer board.mu.Unlock()
	t.Logf("Dispatch received %q", board.requests)
	if listed := slices.Index(board.requests, "GET /api/v1/issues/"+row.Issue+"/artifacts"); listed >= 0 {
		t.Errorf("the daemon listed %s's documents (request %d of %q): a list answers each document's versions, a read of documents the daemon makes none of",
			row.Issue, listed+1, board.requests)
	}
	want := messageKey("LEGION", row.ID) + "-document"
	if len(board.keys) != 2 || board.keys[0] != want || board.keys[1] != want {
		t.Errorf("uploads went under keys %q, want both runs' uploads under %q, so the second is the first's answer", board.keys, want)
	}
	if versions := board.documents[document.Name]; len(board.documents) != 1 || !slices.Equal(versions, []string{"An earlier list.\n", document.Content}) {
		t.Errorf("Dispatch holds %v, want the one document %s with the row's list as its second version", board.documents, document.Name)
	}
	if len(board.posted) != 1 {
		t.Errorf("posted %q, want the one comment", board.posted)
	}
}
