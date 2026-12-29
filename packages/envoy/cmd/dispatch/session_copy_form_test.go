package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheSessionCopyFormIsOffUnlessOn(t *testing.T) {
	t.Parallel()
	const name = "DISPATCH_SESSION_COPY_FORM"
	for _, row := range []struct {
		label   string
		env     map[string]string
		on      bool
		refused bool
	}{
		{label: "unset"},
		{label: "on", env: map[string]string{name: "on"}, on: true},
		{label: "empty but set", env: map[string]string{name: ""}},
		{label: "blank", env: map[string]string{name: "  "}},
		{label: "padded", env: map[string]string{name: " on "}, on: true},
		{label: "off", env: map[string]string{name: "off"}, refused: true},
		{label: "true", env: map[string]string{name: "true"}, refused: true},
		{label: "1", env: map[string]string{name: "1"}, refused: true},
		{label: "uppercase", env: map[string]string{name: "ON"}, refused: true},
	} {
		t.Run(row.label, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(row.env))
			if row.refused {
				if err == nil || !strings.Contains(err.Error(), name) {
					t.Fatalf("resolveBootConfig with %s=%q: got %v, want a refusal naming the setting", name, row.env[name], err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := (&startupState{boot: boot}).roleHolderDeps(nil).SessionCopyForm; bool(got) != row.on {
				t.Errorf("the outbox stores session copies on Dispatch's form: %t, want %t", got, row.on)
			}
		})
	}
}

func TestADispatchProcessNamesTheProjectOfASendOnlyWithTheFormOn(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("the form %t", on), func(t *testing.T) {
			t.Parallel()
			sends := make(chan map[string]any, 4)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/s1":
					_, _ = w.Write([]byte(`{"session_id":"s1","title":"planner","capabilities":["steer"]}`))
				case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Errorf("decode the send: %v", err)
					}
					sends <- body
					_, _ = w.Write([]byte(`{"event_id":"mention-envelope","recipient":"s1"}`))
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer listener.Close()
			env := map[string]string{"ENVOY_URL": listener.URL}
			if on {
				env["DISPATCH_SESSION_COPY_FORM"] = "on"
			}
			process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{Env: env})
			process.waitHealthy(t)
			key, _ := process.createIssue(t)
			process.mention(t, key, "Please look.", "session:s1")
			sent := testwait.Receive(t, "the mention's send to reach the listener", sends)
			project, _, _ := strings.Cut(key, "-")
			if got, named := sent["project"]; named != on || on && got != project {
				t.Errorf("the send names the project %v, want %s with the form on and none with it off", got, project)
			}
		})
	}
}
