package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestReadSessionRegistrationAsksTheRegistryForTheEntrysInstance(t *testing.T) {
	var method, path, query, bearer string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path, query, bearer = r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"session_id":"ses/dead","client_instance_id":"inst_dead","last_seen":1762560000000}`)
	}))
	defer server.Close()

	registration, err := New(server.URL, "envoy-bearer").ReadSessionRegistration(context.Background(), "ses/dead")
	if err != nil {
		t.Fatalf("ReadSessionRegistration: %v", err)
	}
	want := SessionRegistration{Registered: true, ClientInstanceID: "inst_dead", LastSeen: 1762560000000}
	if registration != want {
		t.Fatalf("ReadSessionRegistration = %+v, want %+v", registration, want)
	}
	if method != http.MethodGet || path != "/v1/registry/ses/dead" || bearer != "Bearer envoy-bearer" {
		t.Fatalf("%s %s with %q, want a GET of the session's registry entry with the listener's bearer", method, path, bearer)
	}
	if query != "include=unresponsive&view=registration" {
		t.Fatalf("query = %q, want both the unresponsive record and the registration view asked for", query)
	}
}

func TestReadSessionRegistrationReadsA404AsNoRegistration(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"no live session ses_gone"}`)
	}))
	defer server.Close()

	registration, err := New(server.URL, "").ReadSessionRegistration(context.Background(), "ses_gone")
	if err != nil {
		t.Fatalf("ReadSessionRegistration = %v, want a registry holding none taken as no failure", err)
	}
	if registration != (SessionRegistration{}) {
		t.Fatalf("ReadSessionRegistration = %+v, want no registration at all", registration)
	}
}

func TestReadSessionRegistrationReadsAnEntryPastTheRefusalBodyLimit(t *testing.T) {
	topics := make([]string, 0, 400)
	for i := range 400 {
		topics = append(topics, fmt.Sprintf("notifications.dispatch.issue.infra-%04d", i))
	}
	entry, err := json.Marshal(map[string]any{
		"session_id": "ses_busy", "client_instance_id": "inst_busy", "last_seen": 1762560000000,
		"topics": topics,
	})
	if err != nil {
		t.Fatalf("build the entry: %v", err)
	}
	if len(entry) <= refusalBodyLimit {
		t.Fatalf("the entry is %d bytes, want one past the %d-byte refusal limit", len(entry), refusalBodyLimit)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(entry)
	}))
	defer server.Close()

	registration, err := New(server.URL, "").ReadSessionRegistration(context.Background(), "ses_busy")
	if err != nil {
		t.Fatalf("ReadSessionRegistration of a %d-byte entry: %v", len(entry), err)
	}
	want := SessionRegistration{Registered: true, ClientInstanceID: "inst_busy", LastSeen: 1762560000000}
	if registration != want {
		t.Fatalf("ReadSessionRegistration = %+v, want %+v", registration, want)
	}
}

func TestReadSessionRegistrationTellsARefusalFromAnEntry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		wantErr string
	}{
		{name: "the body is not an entry at all", status: http.StatusOK, body: `not json`, wantErr: "read the registration"},
		{name: "the bus could not be reached", status: http.StatusServiceUnavailable,
			body: `{"error":"session registry unavailable"}`, wantErr: "503"},
		{name: "the listener failed", status: http.StatusInternalServerError, body: `{"error":"boom"}`, wantErr: "500"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()

			registration, err := New(server.URL, "").ReadSessionRegistration(context.Background(), "ses_implementer")
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ReadSessionRegistration = %+v, %v, want a failure naming %q", registration, err, tc.wantErr)
			}
		})
	}
}
