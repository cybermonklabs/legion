package dispatch

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// The daemon sends each outage write to the dedicated route under the key of the effect that
// raised it, with the obligation and its last start error for a join and nothing else for an end;
// a retry of the same effect sends the same key and body, so Dispatch replays or recovers it. No
// write names an actor: Dispatch takes the writer as the proven daemon of the path's project from
// the caller's credential, so a client made WritesAs a session sends the same bodies.
func TestOutageWritesGoToTheDedicatedRouteUnderTheEffectKey(t *testing.T) {
	t.Parallel()
	type sent struct {
		path, key string
		body      map[string]any
	}
	var got []sent
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		key := r.Header.Get(IdempotencyKeyHeader)
		got = append(got, sent{path: r.URL.Path, key: key, body: body})
		w.Header().Set(IdempotencyKeyHeader, key)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"project":"LEGION","item":3,"issue":"LEGION-77","ended":false}`))
	}))
	t.Cleanup(server.Close)
	client := New(server.URL, BearerTransport(dispatchToken, nil), WritesAs("legion-daemon:EXAMPLE"))
	join := OutageJoin{Project: "LEGION", Item: 3, Effect: 41, Kind: "step", Subject: "LEGION-9/a/1/tester/1", Episode: 17, LastError: "no start error is recorded"}
	for range 2 {
		issue, err := client.OutageJoin(context.Background(), join)
		if err != nil || issue != "LEGION-77" {
			t.Fatalf("join = %q, %v; want LEGION-77", issue, err)
		}
	}
	if err := client.OutageEnd(context.Background(), "LEGION", 3, 42); err != nil {
		t.Fatalf("end: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("sent %d requests, want 3", len(got))
	}
	for i, want := range []struct {
		key    string
		action string
	}{{"core-outage:LEGION:3:41", "join"}, {"core-outage:LEGION:3:41", "join"}, {"core-outage:LEGION:3:42", "end"}} {
		if got[i].path != "/api/v2/projects/LEGION/legion-outages" || got[i].key != want.key || got[i].body["action"] != want.action {
			t.Fatalf("request %d = %s key %q action %v, want the dedicated route under %q, %s", i, got[i].path, got[i].key, got[i].body["action"], want.key, want.action)
		}
		if actor, has := got[i].body["actor"]; has {
			t.Fatalf("request %d names the actor %v, want none: Dispatch takes the project's proven daemon from the credential", i, actor)
		}
	}
	if got[0].body["last_error"] != join.LastError || got[0].body["subject"] != join.Subject || got[0].body["episode"] != float64(17) {
		t.Fatalf("join body = %v, want the obligation and its last start error", got[0].body)
	}
	if _, has := got[2].body["last_error"]; has || got[2].body["subject"] != nil {
		t.Fatalf("end body = %v, want no obligation and no error", got[2].body)
	}
}
