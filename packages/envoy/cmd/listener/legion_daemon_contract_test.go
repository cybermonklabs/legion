package main

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/listener/legionregistry"
	"github.com/sjawhar/envoy/internal/listener/legionregistrytest"
	"github.com/sjawhar/envoy/internal/listener/parttest"
	"github.com/sjawhar/envoy/internal/logging"
)

const daemonWritesFixture = "testdata/legion-daemon-writes.json"

func TestTheLegionDaemonsRegistryWritesAreTakenByTheRealMux(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(daemonWritesFixture)
	if err != nil {
		t.Fatalf("read %s: %v", daemonWritesFixture, err)
	}
	var writes []struct {
		Route  string          `json:"route"`
		Method string          `json:"method"`
		Path   string          `json:"path"`
		Body   json.RawMessage `json:"body"`
	}
	if err := json.Unmarshal(data, &writes); err != nil {
		t.Fatalf("decode %s: %v", daemonWritesFixture, err)
	}
	if len(writes) == 0 {
		t.Fatalf("%s holds no write", daemonWritesFixture)
	}

	client := parttest.Client(t)
	store, err := legionagents.Open(t.Context(), client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	registry := legionregistry.Open(client.Conn, logging.New("test"), legionagents.WithReplicas(1))
	t.Cleanup(func() { registry.Close(context.Background()) })
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, legionAgents: registry}, logging.New("test"))
	listener := &legionregistrytest.Listener{Routes: routes, Store: store}
	for _, write := range writes {
		answer := listener.Want(t, http.StatusOK, write.Method, write.Path, string(write.Body))
		if write.Route == "PUT /v1/legion/projects/{project}" {
			stored := legionregistrytest.Decode[legionagents.Project](t, answer)
			if !stored.Answering || stored.UpdatedAt == "" {
				t.Fatalf("the stored answering record = %s, want the daemon's own", answer)
			}
			continue
		}
		var sent struct {
			Entries []legionagents.Entry `json:"entries"`
			legionagents.Entry
		}
		if err := json.Unmarshal(write.Body, &sent); err != nil {
			t.Fatalf("decode the daemon's %s body: %v", write.Route, err)
		}
		for _, entry := range append(sent.Entries, sent.Entry) {
			if entry.SessionID == "" {
				continue
			}
			stored := listener.Stored(t, entry.SessionID)
			if stored.LegionProject != entry.LegionProject || stored.Issue != entry.Issue || stored.Role != entry.Role ||
				stored.RoleToken != entry.RoleToken || stored.Title != entry.Title || stored.Harness != entry.Harness ||
				stored.StartedAt != entry.StartedAt || stored.RecordedAt == "" {
				t.Fatalf("%s stored %#v, want the daemon's entry %#v", write.Route, stored, entry)
			}
		}
	}
}
