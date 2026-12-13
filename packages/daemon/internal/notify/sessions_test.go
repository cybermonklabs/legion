package notify

import (
	"bufio"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestListSessionsReadsEverySessionWithItsLastRegistration(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" || r.URL.Query().Get("include") != "unresponsive" {
			t.Errorf("session read = %s %s, want the whole list including unresponsive sessions", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "Bearer listener-token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[
			{"session_id":"live-session","state":"live","last_seen":1762962661000,"roles":["workflow-role"],"topics":["a"]},
			{"session_id":"stalled-session","state":"unresponsive","last_seen":1762962541000,"roles":[]}
		]`)
	}))
	defer server.Close()

	sessions, err := New(server.URL, "listener-token").ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []ListedSession{
		{Session: "live-session", State: StateLive, LastSeen: time.UnixMilli(1762962661000), Roles: []string{"workflow-role"}},
		{Session: "stalled-session", State: StateUnresponsive, LastSeen: time.UnixMilli(1762962541000), Roles: []string{}},
	}
	if !reflect.DeepEqual(sessions, want) {
		t.Fatalf("sessions = %+v, want %+v", sessions, want)
	}
	if !sessions[0].Live() || sessions[1].Live() {
		t.Fatalf("live session = %t, stalled session = %t", sessions[0].Live(), sessions[1].Live())
	}
}

func TestListSessionsReadsTheRolesEachSessionHolds(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `[
			{"session_id":"controller-session","state":"live","last_seen":1762962661000,"roles":["controller-role","another-role"]},
			{"session_id":"no-roles","state":"live","last_seen":1762962661000,"roles":[]},
			{"session_id":"older-listener","state":"live","last_seen":1762962661000}
		]`)
	}))
	defer server.Close()

	sessions, err := New(server.URL, "").ListSessions(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 3 {
		t.Fatalf("sessions = %+v, want the three registered sessions", sessions)
	}
	for i, session := range sessions {
		if session.HoldsRole("controller-role") != (i == 0) {
			t.Errorf("session %q holds controller role = %t", session.Session, session.HoldsRole("controller-role"))
		}
	}
	if !sessions[0].HoldsRole("another-role") {
		t.Error("the session's second role was lost")
	}
}

func TestListSessionsTellsARefusalFromAList(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		body   string
		list   bool
	}{
		{name: "empty list", status: http.StatusOK, body: "[]", list: true},
		{name: "refilling", status: http.StatusServiceUnavailable, body: `{"error":"refilling","code":"refilling"}`},
		{name: "unavailable bus", status: http.StatusServiceUnavailable, body: `{"error":"message bus unavailable"}`},
		{name: "object", status: http.StatusOK, body: `{"error":"not a list"}`},
		{name: "null", status: http.StatusOK, body: "null"},
		{name: "truncated", status: http.StatusOK, body: `[{"session_id":"unfinished"`},
		{name: "unauthorized", status: http.StatusUnauthorized, body: `{"error":"unauthorized"}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				_, _ = io.WriteString(w, row.body)
			}))
			defer server.Close()
			sessions, err := New(server.URL, "").ListSessions(context.Background())
			if row.list {
				if err != nil || len(sessions) != 0 {
					t.Fatalf("empty list = %+v, %v", sessions, err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "session list") || sessions != nil {
				t.Fatalf("unanswered list = %+v, %v; want an error naming the session list", sessions, err)
			}
		})
	}
}

func TestListSessionsReadsCapturedListenerShapes(t *testing.T) {
	t.Parallel()
	registered := time.UnixMilli(1797199885237)
	const capturedRole = "legion-legion-legion-1-implementer"
	for _, row := range []struct {
		name   string
		status int
		state  string
		failed bool
	}{
		{name: "empty.json", status: http.StatusOK},
		{name: "live.json", status: http.StatusOK, state: StateLive},
		{name: "unresponsive.json", status: http.StatusOK, state: StateUnresponsive},
		{name: "gone.json", status: http.StatusOK},
		{name: "constructed-refilling.json", status: http.StatusServiceUnavailable, failed: true},
		{name: "constructed-bus-unavailable.json", status: http.StatusServiceUnavailable, failed: true},
		{name: "constructed-truncated.json", status: http.StatusOK, failed: true},
		{name: "constructed-malformed.json", status: http.StatusOK, failed: true},
		{name: "constructed-non-array.json", status: http.StatusOK, failed: true},
		{name: "method-refusal.http", failed: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			body, err := os.ReadFile(filepath.Join("testdata", "sessions", row.name))
			if err != nil {
				t.Fatal(err)
			}
			status := row.status
			var headers http.Header
			if status == 0 {
				response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(body)), &http.Request{Method: http.MethodPost})
				if err != nil {
					t.Fatal(err)
				}
				status, headers = response.StatusCode, response.Header
				body, err = io.ReadAll(response.Body)
				_ = response.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				for key, values := range headers {
					for _, value := range values {
						w.Header().Add(key, value)
					}
				}
				w.WriteHeader(status)
				_, _ = w.Write(body)
			}))
			defer server.Close()
			got, err := New(server.URL, "").ListSessions(context.Background())
			if row.failed {
				if err == nil || got != nil {
					t.Fatalf("a failed list was read as %+v, %v", got, err)
				}
				return
			}
			want := []ListedSession{}
			if row.state != "" {
				want = append(want, ListedSession{
					Session: "ses_capture", State: row.state, LastSeen: registered, Roles: []string{capturedRole},
				})
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatalf("ListSessions = %+v, %v; want %+v", got, err, want)
			}
		})
	}
}
