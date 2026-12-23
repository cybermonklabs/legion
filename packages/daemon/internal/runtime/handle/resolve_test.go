package handle

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestResolveRefusesStaleEpoch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		startRun, run int64
		mode          int64
		state         string
		wantStale     bool
	}{
		{"current", 5, 5, 2, "open", false},
		{"old run", 5, 4, 2, "open", true},
		{"closed run with queued start", 4, 4, 2, "stale", true},
		{"old mode", 5, 5, 1, "open", true},
		{"cancelled", 5, 5, 2, "cancelled", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+key {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"TEST-1","request_id":"e115361e-9b32-48bd-a1d2-15ffe72d7132","task_id":"build","step_id":null,"role":"implementer","role_definition":null,"model":null,"brief":"Publish the greeting.","task_text":null,"inputs":[],"checkout":{"repo":"example/widgets","ref":"main","commit":null,"base":"main","copy_key":null,"pod_key":null},"run_epoch":%d,"mode_epoch":%d,"state":%q}`, key, row.run, row.mode, row.state)
			}))
			t.Cleanup(server.Close)
			resolver := Resolver{base: server.URL, client: *server.Client()}
			start := runtime.SessionStart{Issue: "TEST-1", Role: "implementer", RequestID: "e115361e-9b32-48bd-a1d2-15ffe72d7132", RuntimeHandle: key, RunEpoch: row.startRun, ModeEpoch: 2}
			got, err := resolver.Resolve(t.Context(), start)
			if row.wantStale {
				if !errors.Is(err, runtime.ErrStaleHandle) {
					t.Fatalf("Resolve = %v, want stale_handle", err)
				}
				if got.Brief != nil || got.Checkout != nil {
					t.Fatal("the refused launch received work from the obsolete handle")
				}
				return
			}
			if err != nil || got.Brief == nil || *got.Brief != "Publish the greeting." || got.Checkout == nil || got.Checkout.Repo != "example/widgets" {
				t.Fatalf("Resolve = %+v, %v; want the brief and checkout", got, err)
			}
		})
	}
}
