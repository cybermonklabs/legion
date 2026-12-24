package handle

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

func TestRuntimeCredentialReadDoesNotPrintItsConfiguredPath(t *testing.T) {
	t.Parallel()
	const marker = "private-config-value"
	client := New("http://127.0.0.1:1", filepath.Join(t.TempDir(), marker))
	_, err := client.Inspect(t.Context(), "rh_0149118c-5d06-43bb-8027-50f529d29856")
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected the missing credential file error, got %v", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Error("the credential read error disclosed the configured path")
	}
}

func TestResolveRefusesStaleEpoch(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		startRun, run int64
		mode          int64
		state         string
		wantStale     bool
		change        func(*runtime.SessionStart)
	}{
		{"current", 5, 5, 2, "open", false, nil},
		{"old run", 5, 4, 2, "open", true, nil},
		{"closed run with queued start", 4, 4, 2, "stale", true, nil},
		{"old mode", 5, 5, 1, "open", true, nil},
		{"cancelled", 5, 5, 2, "cancelled", true, nil},
		{"another issue", 5, 5, 2, "open", true, func(s *runtime.SessionStart) { s.Issue = "TEST-2" }},
		{"another role", 5, 5, 2, "open", true, func(s *runtime.SessionStart) { s.Role = "tester" }},
		{"another request", 5, 5, 2, "open", true, func(s *runtime.SessionStart) { s.RequestID = "14738eae-a423-4852-8cc5-a2c7d2e32ef5" }},
		{"another handle", 5, 5, 2, "open", true, func(s *runtime.SessionStart) { s.RuntimeHandle = "rh_1900531f-258e-498c-8839-6e84fca462a8" }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const key = "rh_0149118c-5d06-43bb-8027-50f529d29856"
			start := runtime.SessionStart{Issue: "TEST-1", Role: "implementer", RequestID: "e115361e-9b32-48bd-a1d2-15ffe72d7132", RuntimeHandle: key, RunEpoch: row.startRun, ModeEpoch: 2}
			if row.change != nil {
				row.change(&start)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/runtime-handles/"+start.RuntimeHandle {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprintf(w, `{"runtime_handle":%q,"issue_key":"TEST-1","request_id":"e115361e-9b32-48bd-a1d2-15ffe72d7132","task_id":"build","step_id":null,"role":"implementer","role_definition":null,"model":null,"brief":"Publish the greeting.","task_text":null,"inputs":[],"checkout":{"repo":"example/widgets","ref":"main","commit":null,"base":"main","copy_key":null,"pod_key":null},"run_epoch":%d,"mode_epoch":%d,"state":%q}`, key, row.run, row.mode, row.state)
			}))
			t.Cleanup(server.Close)
			resolver := Resolver{base: server.URL, client: *server.Client()}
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
