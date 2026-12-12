package collect

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/sim/raw"
)

// The former root appears only in the native handover, not in the project listing,
// current detail or another log line. Its history must reach the built window.
func TestCollectionFetchesTheFormerRootNeededByANativeHandover(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureWithoutReads(t, out)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/issues/ACME-90":
			fmt.Fprint(w, issueReuseDetail("ACME-90", "", nil))
		case "/api/v1/issues/ACME-90/events":
			fmt.Fprint(w, `[{"id":901,"seq":1,"issue_key":"ACME-90","project":"ACME","type":"issue.created","actor":{"kind":"user","id":"person-1"},"created_at":"2001-03-05T09:00:00Z","payload":{"key":"ACME-90","project":"ACME","status":"todo","priority":2,"rank":"a","parent":null,"blocked_by":[],"labels":["legion"],"changed":["status"]}}]`)
		default:
			fixture.serveDispatch(t, w, r)
		}
	}))
	t.Cleanup(server.Close)
	cfg := fixture.cfg
	cfg.DispatchURL = server.URL
	cfg.Logs = append(cfg.Logs, writeInput(t, t.TempDir(), "handover.jsonl", `{"time":"2001-03-05T11:00:00Z","msg":"admission hand-over","issue":"ACME-1","tree":"ACME-90","linger":1}`+"\n"))
	if _, err := Collect(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	w, err := raw.Build(out, raw.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	root := w.Issues["ACME-90"]
	if root == nil || len(root.Status) != 1 || root.Status[0].Status != "todo" || len(root.Timeline.Entries) != 1 {
		t.Fatalf("collection lost the former root's usable workflow history: %+v", root)
	}
	handovers := w.Issues["ACME-1"].Timeline.Handovers
	if len(handovers) != 1 || handovers[0].From != root.Key {
		t.Errorf("built handover cannot resolve its former root: %+v", handovers)
	}
}
