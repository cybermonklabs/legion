package daemon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func assertNativeCloseWaitSurfaces(t *testing.T, src *source, st *store.Store, key string, want []api.CloseWaitHeadView) {
	t.Helper()
	server := api.NewServer("127.0.0.1", 0, api.Options{
		Project: "legion", State: src, StateTransactions: st.Pool(), OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler
	read := func(path string, answer any) {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path, nil).WithContext(t.Context())
		r.Header.Set("Authorization", "Bearer "+testOperatorToken)
		r.Header.Set("Legion-Plugin-Contract", strconv.Itoa(api.DaemonAPIVersion()))
		response := httptest.NewRecorder()
		server.ServeHTTP(response, r)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %s", path, response.Code, response.Body)
		}
		if err := json.Unmarshal(response.Body.Bytes(), answer); err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
	}
	var state api.State
	read("/legion/v1/state", &state)
	issue, ok := state.Issues[key]
	if !ok {
		t.Fatalf("the full state omitted its own issue %s", key)
	}
	var record api.Issue
	read("/legion/v1/issues/"+key+"/record", &record)
	for _, read := range []struct {
		path  string
		issue api.Issue
	}{{"/state", issue}, {"/record", record}} {
		if read.issue.Key != key {
			t.Fatalf("%s named %s, want %s", read.path, read.issue.Key, key)
		}
		var got []api.CloseWaitHeadView
		if read.issue.CloseWait != nil {
			got = read.issue.CloseWait.InFlight
		}
		if !slices.EqualFunc(got, want, func(a, b api.CloseWaitHeadView) bool {
			return a.Task == b.Task && a.Head == b.Head && a.Since.Equal(b.Since)
		}) {
			t.Errorf("%s closeWait.inFlight = %+v, want %+v", read.path, got, want)
		}
	}
}

func TestDaemonServesNativeCloseWaitFromDispatch(t *testing.T) {
	rig := newObservedRig(t)
	const key = "LEGION-301"
	since := observedAt.Add(-time.Hour)
	head := api.CloseWaitHeadView{Task: "build", Head: "0123456789abcdef0123456789abcdef01234567", Since: since}
	var cleared atomic.Bool
	var reads atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+key+"/workflow" {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		body := map[string]any{
			"issue": key, "project": "LEGION", "revision": 100,
			"open": true, "status": "in_progress", "labeled": true, "admission": map[string]bool{"eligible": true},
			"plan": map[string]any{"id": "selected-plan", "tasks": []map[string]any{{"id": "build", "role": "implementer", "merges": true}}},
		}
		if !cleared.Load() {
			body["closeWait"] = map[string]any{"inFlight": []api.CloseWaitHeadView{head}}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Errorf("write the Dispatch fixture: %v", err)
		}
	}))
	t.Cleanup(upstream.Close)
	client := dispatch.New(upstream.URL, api.DaemonAPIVersion(), upstream.Client().Transport)
	runtime := &workflowRuntime{pool: rig.claims.Pool(), bootStore: rig.claims, records: rig.scoped,
		dispatchProject: "LEGION", log: quietLogger(), now: func() time.Time { return observedAt }}
	for _, want := range [][]api.CloseWaitHeadView{{head}, nil} {
		snapshot, err := client.WorkflowSnapshot(t.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		if err := runtime.applyTaskSnapshot(t.Context(), snapshot, client, nil); err != nil {
			t.Fatalf("apply the native Dispatch snapshot: %v", err)
		}
		before := reads.Load()
		assertNativeCloseWaitSurfaces(t, rig.src, rig.claims, key, want)
		if after := reads.Load(); after != before {
			t.Errorf("serving the daemon state and issue record made %d additional Dispatch requests", after-before)
		}
		cleared.Store(true)
	}
	if reads.Load() != 2 {
		t.Errorf("read the exact Dispatch workflow %d times, want 2", reads.Load())
	}
}
