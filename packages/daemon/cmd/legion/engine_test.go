package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/engineevent"
)

func TestEngineEventsCommand(t *testing.T) {
	// The command reads its machine identity from the process environment.
	const valid = `{"event_id":"dispatch-9","event_seq":9,"type":"issue.status_changed","issue_key":"RIG-1","project":"RIG","revision":6,"run_epoch":2,"mode":"a2","mode_epoch":1,"committed_at":"2026-01-01T00:00:00Z","payload":{"old_status":"backlog","new_status":"todo","writer_kind":"person","reason":"direct","request_id":null,"previous_run_epoch":2}}`
	for _, tc := range []struct {
		name string
		wire string
		code int
	}{
		{"valid", valid, 0},
		{"missing epoch after a valid row", valid + "," + strings.Replace(valid, `"run_epoch":2,`, "", 1), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := make(chan struct{}, 2)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v2/engine/events" || r.URL.Query().Get("project") != "DEMO" || r.URL.Query().Get("after") != "0" || r.Header.Get("Authorization") != "DPoP "+controllerBrokerToken || r.Header.Get("DPoP") == "" {
					http.Error(w, "wrong event request", http.StatusBadRequest)
					return
				}
				served <- struct{}{}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprintf(w, `{"events":[%s],"next_after":9}`, tc.wire)
			}))
			defer server.Close()
			broker := newStubBrokerFixingASession(t, "", "legion-daemon:DEMO")
			(&operatorMachine{t: t, dir: t.TempDir()}).provesAnIdentity(broker)
			t.Setenv("AGENT_SECRETS_KEY_DIR", "")
			config, _ := workflowConfig(t, 1234, "")
			rewrite(t, config, "https://dispatch.test", server.URL)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"legion", "engine", "events", "--project", "DEMO", "--after", "0", "--config", config}, &stdout, &stderr)
			if code != tc.code || len(served) != 1 {
				t.Fatalf("exit %d, served %d; want %d and one Dispatch read; stdout %q stderr %q", code, len(served), tc.code, &stdout, &stderr)
			}
			if sessions := broker.tradedSessions(); len(sessions) != 1 || sessions[0] != "legion-daemon:DEMO" {
				t.Fatalf("the engine read traded for sessions %v, want the DEMO daemon", sessions)
			}
			if tc.code != 0 {
				if stdout.Len() != 0 || !strings.Contains(stderr.String(), "run_epoch") {
					t.Fatalf("malformed event printed %q with diagnostic %q", &stdout, &stderr)
				}
				return
			}
			var event engineevent.IssueStatusChangedEngine
			if err := json.Unmarshal(stdout.Bytes(), &event); err != nil {
				t.Fatalf("read output %q: %v", &stdout, err)
			}
			if event.Type != "issue.status_changed" || event.Revision != 6 || event.RunEpoch != 2 || event.Payload.NewStatus != "todo" {
				t.Fatalf("unexpected status event: %+v", event)
			}
		})
	}
}

func TestEngineEventsDoesNotAcceptBearerOverrides(t *testing.T) {
	t.Parallel()
	for _, flag := range []string{"--dispatch-url", "--dispatch-token-file"} {
		var stdout, stderr bytes.Buffer
		if code := run(t.Context(), []string{"legion", "engine", "events", flag, "value"}, &stdout, &stderr); code != 2 ||
			!strings.Contains(stderr.String(), "unknown flag: "+flag) {
			t.Errorf("%s: exit %d, stdout %q, stderr %q", flag, code, &stdout, &stderr)
		}
	}
}

func TestEngineSnapshotCommand(t *testing.T) {
	const issue = `{"issue_key":"DEMO-7","status":"todo","revision":6,"run_epoch":3,"mode":"a2","mode_epoch":1,"mode_state":"active","legion":true,"eligible":false,"eligibility_revision":0,"close_basis_holds":false,"basis_revision":0,"goal_id":null,"goal_opened_at":null,"created_at":"2026-01-01T00:00:00Z"}`
	const snapshot = `{"project":"DEMO","watermark":19,"rank":{"rank_revision":0,"ordered_keys":[]},"issues":[` + issue + `],"obligations":[],"session_requests":[],"plans":[],"architect_authority":[]}`
	for _, tc := range []struct {
		name, wire string
		wantExit   int
		wantIssues int
	}{
		{"current snapshot", snapshot, 0, 1},
		{"empty project", strings.Replace(snapshot, issue, "", 1), 0, 0},
		{"missing watermark", strings.Replace(snapshot, `"watermark":19,`, "", 1), 1, 0},
		{"missing issues", strings.Replace(snapshot, `"issues":[`+issue+`],`, "", 1), 1, 0},
		{"other project", strings.Replace(snapshot, `"project":"DEMO"`, `"project":"OTHER"`, 1), 1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			served := make(chan struct{}, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != "GET" || r.URL.Path != "/api/v2/engine/snapshot" || r.URL.Query().Get("project") != "DEMO" ||
					r.Header.Get("Authorization") != "DPoP "+controllerBrokerToken || r.Header.Get("DPoP") == "" {
					http.Error(w, "wrong snapshot request", http.StatusBadRequest)
					return
				}
				select {
				case served <- struct{}{}:
				default:
					t.Error("command read the snapshot again")
				}
				w.Header().Set("Content-Type", "application/json")
				fmt.Fprint(w, tc.wire)
			}))
			defer server.Close()
			broker := newStubBrokerFixingASession(t, "", "legion-daemon:DEMO")
			(&operatorMachine{t: t, dir: t.TempDir()}).provesAnIdentity(broker)
			t.Setenv("AGENT_SECRETS_KEY_DIR", "")
			config, _ := workflowConfig(t, 1234, "")
			rewrite(t, config, "https://dispatch.test", server.URL)
			var stdout, stderr bytes.Buffer
			code := run(t.Context(), []string{"legion", "engine", "snapshot", "--project", "DEMO", "--config", config}, &stdout, &stderr)
			if code != tc.wantExit || len(served) != 1 {
				t.Fatalf("exit %d, served %d; want %d and one Dispatch read; stdout %q stderr %q", code, len(served), tc.wantExit, &stdout, &stderr)
			}
			if tc.wantExit != 0 {
				if stdout.Len() != 0 {
					t.Fatalf("an unreadable snapshot printed %q", &stdout)
				}
				return
			}
			var got engineevent.EngineSnapshot
			if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
				t.Fatalf("read snapshot output %q: %v", &stdout, err)
			}
			if got.Watermark != 19 || got.Project != "DEMO" || got.Issues == nil || len(got.Issues) != tc.wantIssues {
				t.Fatalf("unexpected snapshot: %+v", got)
			}
			if tc.wantIssues == 1 && (got.Issues[0].IssueKey != "DEMO-7" || got.Issues[0].RunEpoch != 3) {
				t.Fatalf("unexpected issue: %+v", got.Issues[0])
			}
		})
	}
}
