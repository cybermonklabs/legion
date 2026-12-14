package notify

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestListenerCredentialsAreSelectedBeforeEachCall(t *testing.T) {
	heard := make(chan string, 16)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		heard <- r.Header.Get("Authorization")
		switch r.URL.Path {
		case "/v1/messages/publish":
			io.WriteString(w, `{"holder":"ses_holder"}`)
		case "/v1/roles/role":
			io.WriteString(w, `{"holder":"ses_holder","last_seen":1}`)
		case "/v1/registry/session":
			io.WriteString(w, `{"client_instance_id":"instance","last_seen":1}`)
		case "/v1/sessions/session":
			io.WriteString(w, `{"deleted":true}`)
		default:
			t.Errorf("unexpected listener request %s", r.URL)
		}
	}))
	defer server.Close()
	file := filepath.Join(t.TempDir(), "platform-token")
	if err := os.WriteFile(file, []byte("platform-delete"), 0600); err != nil {
		t.Fatal(err)
	}
	var call Call
	authentication := Authentication{Bearer: "first"}
	var failure error
	var selections int
	p := NewWithTransport(server.URL, presentingTransport{authorization: "DPoP broker"}).StopsAs(file).AuthenticatesWith(func(selected Call) (Authentication, error) {
		call = selected
		selections++
		return authentication, failure
	})
	for _, operation := range []struct {
		name string
		call Call
		run  func() error
	}{
		{"publish", PublishCall, func() error {
			_, err := p.Publish(t.Context(), "notifications.team.example", "notice", nil, "one")
			return err
		}},
		{"kept", PublishCall, func() error {
			_, err := p.PublishKept(t.Context(), "notifications.team.example", "notice", nil, "two")
			return err
		}},
		{"role", RoleReadCall, func() error { _, _, err := p.RoleHolder(t.Context(), "role"); return err }},
		{"registration", RegistrationReadCall, func() error { _, err := p.ReadSessionRegistration(t.Context(), "session"); return err }},
	} {
		t.Run(operation.name, func(t *testing.T) {
			for _, selected := range []struct {
				authentication Authentication
				want           string
			}{
				{Authentication{UseBaseTransport: true}, "DPoP broker"},
				{Authentication{Bearer: "first"}, "Bearer first"},
				{Authentication{Bearer: "rotated"}, "Bearer rotated"},
				{Authentication{UseBaseTransport: true}, "DPoP broker"},
			} {
				authentication = selected.authentication
				before := selections
				if err := operation.run(); err != nil {
					t.Fatal(err)
				}
				got := testwait.Receive(t, "the call's captured credential", heard)
				if got != selected.want || call != operation.call || selections != before+1 {
					t.Fatalf("call selected %v (%d selections) with unexpected credential", call, selections-before)
				}
			}
			before := len(heard)
			failure = errors.New("credential unavailable")
			if err := operation.run(); err == nil {
				t.Fatal("an unavailable credential sent a request")
			}
			if len(heard) != before {
				t.Fatal("an unavailable credential fell back to shared")
			}
			failure = nil
		})
	}
	failure = errors.New("publication held")
	before := selections
	if _, err := p.DeleteSession(context.Background(), "session", DeleteConditions{NotRegisteredAfter: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the delete's captured credential", heard); got != "Bearer platform-delete" || selections != before {
		t.Fatal("delete did not keep StopsAs's independent credential")
	}
	p.StopsAs("")
	before = selections
	if _, err := p.DeleteSession(t.Context(), "session", DeleteConditions{}); err == nil {
		t.Fatal("a delete ignored its state-dependent credential refusal")
	}
	if len(heard) != 0 || call != DeleteCall || selections != before+1 {
		t.Fatal("a refused delete sent a request or failed to select its own credential")
	}
	failure = nil
	authentication = Authentication{UseBaseTransport: true}
	if _, err := p.DeleteSession(t.Context(), "session", DeleteConditions{}); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the base delete credential", heard); got != "DPoP broker" {
		t.Fatal("an allowed base delete lost its broker transport")
	}
}
