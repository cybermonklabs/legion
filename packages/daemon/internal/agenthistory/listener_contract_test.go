package agenthistory

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/registrywrite"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const listenerWritesFixture = "../../../envoy/cmd/listener/testdata/legion-daemon-writes.json"

type listenerWrite struct {
	Route  string          `json:"route"`
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Body   json.RawMessage `json:"body"`
}

type recordingListener struct {
	*httptest.Server
	mu     sync.Mutex
	writes []listenerWrite
}

func newRecordingListener(t *testing.T) *recordingListener {
	t.Helper()
	listener := &recordingListener{}
	listener.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read %s %s: %v", r.Method, r.URL.Path, err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		listener.mu.Lock()
		listener.writes = append(listener.writes, listenerWrite{Method: r.Method, Path: r.URL.Path, Body: body})
		listener.mu.Unlock()
		_, _ = w.Write([]byte(`{}`))
	}))
	t.Cleanup(listener.Close)
	return listener
}

func TestTheMirrorsWritesAreTheOnesTheFixtureHolds(t *testing.T) {
	listener := newRecordingListener(t)
	ctx := t.Context()
	st, _ := migratedStore(t)
	history := testerRow(t, "ses-history", 0)
	history.RecordedAt = history.StartedAt
	if _, err := st.RegisterConversation(ctx, history); err != nil {
		t.Fatal(err)
	}
	registered := testerRow(t, "ses-registered", 5)
	log := (&logs{}).logger()
	mirror := NewMirror(MirrorConfig{
		BaseURL: listener.URL, Token: listenerToken, Project: legionProject, Answering: true,
		Store: st, Log: log,
	})
	mirror.Put(registered)
	mirror.Put(store.AgentConversation{
		Session: "ses-controller", Project: legionProject, Role: claim.RoleController, Token: claim.ControllerToken(legionProject),
		Harness: runtime.BackendOmp, Location: "/sessions/ses-controller.jsonl",
		StartedAt: time.Date(2026, 10, 20, 9, 10, 0, 0, time.UTC), Source: store.ConversationRegistered,
	})
	mirror.Put(store.AgentConversation{
		Session: "ses-retro-in-place", Project: legionProject, Issue: "LEGION-7", Role: "retro", Token: "legion-sjawharlegion-legion-7-place-1",
		Harness: runtime.BackendOmp, Location: "/sessions/ses-retro-in-place.jsonl",
		StartedAt: time.Date(2026, 10, 20, 9, 15, 0, 0, time.UTC), Source: store.ConversationRegistered,
	})

	registeredAt := time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)
	mirror.beat(ctx, registeredAt)
	if result := mirror.writeAll(ctx); result != registrywrite.Sent {
		t.Fatalf("the mirror's writes came to %v, want every one sent", result)
	}

	codex := supervise.Claim{
		Token: "legion-sjawharlegion-legion-7-implementer-2", Project: legionProject, Tree: "LEGION-1", Issue: "LEGION-7",
		Role: claim.RoleImplementer, Session: "019a2e51-f158-78d3-8cce-c93ee37ddc8e",
		SessionFile: "/state/codex/1/sessions/2026/10/26/rollout-2026-10-26T12-00-00-019a2e51-f158-78d3-8cce-c93ee37ddc8e.jsonl",
		SessionRun:  supervise.SessionRun{Backend: runtime.BackendCodex},
	}
	recorder := Recorder{
		Store: st, Harness: func(claim.Role) runtime.Backend { return runtime.BackendCodex },
		Now: func() time.Time { return registeredAt }, Mirror: mirror, Log: log,
	}
	recorder.Registered(ctx, codex)
	got, found, err := st.AgentConversation(ctx, codex.Session)
	if err != nil || !found || got.Session != codex.Session || got.Harness != "codex" ||
		got.Source != store.ConversationRegistered || got.Project != codex.Project || got.Issue != codex.Issue ||
		got.Role != codex.Role || got.Token != codex.Token || got.Location != codex.SessionFile {
		t.Fatalf("Codex registration recorded %+v, found %t, err %v; want the actual Codex session and claim", got, found, err)
	}
	if result := mirror.writeAll(ctx); result != registrywrite.Sent {
		t.Fatalf("the Codex registration write came to %v, want sent", result)
	}

	want := readListenerWrites(t)
	listener.mu.Lock()
	defer listener.mu.Unlock()
	if len(listener.writes) != len(want) {
		t.Fatalf("the mirror made %d writes, want the fixture's %d", len(listener.writes), len(want))
	}
	for i, made := range listener.writes {
		if made.Method != want[i].Method || made.Path != want[i].Path {
			t.Fatalf("write %d = %s %s, want %s %s", i, made.Method, made.Path, want[i].Method, want[i].Path)
		}
		if got, expected := decodeJSON(t, made.Body), decodeJSON(t, want[i].Body); !reflect.DeepEqual(got, expected) {
			t.Fatalf("%s body = %s, want %s (update %s, which the listener's own contract test replays)",
				want[i].Route, made.Body, want[i].Body, listenerWritesFixture)
		}
	}
}

func readListenerWrites(t *testing.T) []listenerWrite {
	t.Helper()
	data, err := os.ReadFile(listenerWritesFixture)
	if err != nil {
		t.Fatalf("read the listener contract fixture: %v", err)
	}
	var writes []listenerWrite
	if err := json.Unmarshal(data, &writes); err != nil {
		t.Fatalf("decode the listener contract fixture: %v", err)
	}
	return writes
}

func decodeJSON(t *testing.T, data []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode %s: %v", data, err)
	}
	return value
}
