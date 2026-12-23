package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	nats "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestSessionListShowsStandingMarksAfterPresenceExpires(t *testing.T) {
	t.Parallel()
	d, clock := stalledSessionsRig(t)
	register(t, d, "asleep", session.SessionEntry{MachineID: "test-machine", Title: "before suspend", Projects: []string{"OUT"}})
	clock.advance(3 * time.Hour)
	d.sessions.PruneLapsed()
	register(t, d, "awake", session.SessionEntry{MachineID: "test-machine", Title: "running", Projects: []string{"OUT"}})
	const markedAt = "2026-12-22T08:09:10.123456789Z"
	marks := fakeSessionMarks(t, map[string]string{
		"asleep":    `{"standing":{},"marked_at":"` + markedAt + `","host":"example-devpods","title":"waiting","visibility":{"projects":["OUT"]}}`,
		"unknown":   `{"standing":{},"marked_at":"` + markedAt + `","host":"example-devpods","title":"hidden","visibility":{"unknown":{}}}`,
		"missing":   `{"standing":{},"marked_at":"` + markedAt + `","host":"example-devpods","title":"hidden"}`,
		"oversized": `{"standing":{},"marked_at":"` + markedAt + `","host":"example-devpods","title":"` + strings.Repeat("é", 129) + `","visibility":{"projects":[]}}`,
	})
	handler := sessionsHandler(d.registry, d.sessions, nil, nil, sessionListingOptions{marks: marks.read})
	const path = "/v1/sessions?include=suspended"
	check := func(path, body string, want ...string) {
		t.Helper()
		var oldRows []struct {
			SessionID string `json:"session_id"`
		}
		if err := json.Unmarshal([]byte(body), &oldRows); err != nil {
			t.Fatalf("an old reader cannot read GET %s: %v", path, err)
		}
		if len(oldRows) != len(want) {
			t.Fatalf("GET %s: %s; want ids %v", path, body, want)
		}
		for i, row := range oldRows {
			if row.SessionID != want[i] {
				t.Fatalf("GET %s: %s; want ids %v", path, body, want)
			}
		}
	}
	read := func(path string) string {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	check("/v1/sessions", read("/v1/sessions"), "awake")
	body := read(path)
	check(path, body, "asleep", "awake")
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal([]byte(body), &rows); err != nil {
		t.Fatal(err)
	}
	if row := rows[0]; row.State != "suspended" || row.MarkedAt != markedAt || row.Title != "waiting" || row.Host != "example-devpods" {
		t.Fatalf("suspended row = %+v", row)
	}
	if _, presence := d.sessions.Lookup("asleep"); presence != session.Gone {
		t.Fatalf("mark changed the presence read to %s, want gone", presence)
	}
	for _, tc := range []struct {
		project string
		ids     []string
	}{
		{"OUT", []string{"asleep", "awake"}},
		{"OTHER", nil},
	} {
		response := filteredQueryAtEdge(t, handler, path, "awake", tc.project)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", tc.project, response.Code, response.Body.String())
		}
		check(path, response.Body.String(), tc.ids...)
	}
	for _, state := range []string{"ended", "removing"} {
		marks.set("asleep", `{"`+state+`":{},"marked_at":"`+markedAt+`","visibility":{"projects":["OUT"]}}`)
		check(path, read(path), "awake")
	}
	marks.set("asleep", "")
	check(path, read(path), "awake")
}

type sessionMarkFixture struct {
	records map[string]string
}

func fakeSessionMarks(t *testing.T, records map[string]string) sessionMarkFixture {
	t.Helper()
	return sessionMarkFixture{records: records}
}

func (f sessionMarkFixture) set(id, record string) {
	if record == "" {
		delete(f.records, id)
	} else {
		f.records[id] = record
	}
}

func (f sessionMarkFixture) read(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
	store := sessionMarkStore{
		keys: func(_ context.Context, bucket, filter string) ([]string, error) {
			if bucket != "envoy_session_marks" || filter != "mark.>" {
				return nil, errors.New("unexpected mark enumeration")
			}
			keys := make([]string, 0, len(f.records))
			for id := range f.records {
				keys = append(keys, "mark."+id)
			}
			return keys, nil
		},
		request: func(_ context.Context, subject string, _ []byte) (*nats.Msg, error) {
			id, ok := strings.CutPrefix(subject, "$JS.API.DIRECT.GET.KV_envoy_session_marks.$KV.envoy_session_marks.mark.")
			if !ok {
				return nil, errors.New("unexpected mark lookup subject")
			}
			reply := nats.NewMsg("reply")
			reply.Header.Set("Nats-Time-Stamp", "2026-12-22T09:10:11.987654321Z")
			if body, found := f.records[id]; found {
				reply.Data = []byte(body)
			} else {
				reply.Header.Set("Status", "404")
			}
			return reply, nil
		},
	}
	return store.list(ctx, ids)
}
