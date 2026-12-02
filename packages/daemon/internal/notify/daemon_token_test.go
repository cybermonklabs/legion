package notify

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// The clean stop presents the token of the daemon's own platform identity from the file
// `envoy_daemon_token_file` names (StopsAs), read again at each stop, so a second stop after the
// file changes presents the new token, as a projected token rotates; a publish on the same client
// still presents `envoy_token_file`'s bearer. With no file named, the stop presents that bearer
// as before. A file that is missing or blank sends no stop at all: the failure names the key, and
// the stop never falls back to the bearer the listener refuses for a session of a closing or
// private project.
//
// The negative control has DeleteSession present p.token: the first stop's bearer is the Envoy
// bearer and the test fails.
func TestTheCleanStopPresentsTheDaemonsOwnToken(t *testing.T) {
	var mu sync.Mutex
	var heard []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		heard = append(heard, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	// take is what the listener heard since the last take.
	take := func() []string {
		mu.Lock()
		defer mu.Unlock()
		taken := heard
		heard = nil
		return taken
	}
	stop := func(t *testing.T, p *HTTPPublisher) error {
		t.Helper()
		_, err := p.DeleteSession(context.Background(), "ses_implementer", DeleteConditions{NotRegisteredAfter: time.Now()})
		return err
	}
	file := filepath.Join(t.TempDir(), "envoy-daemon-token")
	write := func(t *testing.T, token string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatalf("write the daemon's token: %v", err)
		}
	}
	publisher := New(server.URL, "envoy-bearer").StopsAs(file)

	for _, token := range []string{"daemon-token-1", "daemon-token-2"} {
		write(t, token+"\n")
		if err := stop(t, publisher); err != nil {
			t.Fatalf("DeleteSession with %s in the file: %v", token, err)
		}
		if got, want := take(), []string{"DELETE /v1/sessions/ses_implementer Bearer " + token}; !slices.Equal(got, want) {
			t.Fatalf("the stop with %s in the file sent %q, want %q", token, got, want)
		}
	}

	if _, err := publisher.Publish(context.Background(), "notifications.team.daemon-token", "a notice", map[string]string{}, "daemon-token-publish"); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	if got, want := take(), []string{"POST /v1/messages/publish Bearer envoy-bearer"}; !slices.Equal(got, want) {
		t.Fatalf("the publish sent %q, want %q", got, want)
	}

	if err := stop(t, New(server.URL, "envoy-bearer").StopsAs("")); err != nil {
		t.Fatalf("DeleteSession with no daemon token file: %v", err)
	}
	if got, want := take(), []string{"DELETE /v1/sessions/ses_implementer Bearer envoy-bearer"}; !slices.Equal(got, want) {
		t.Fatalf("the stop with no daemon token file sent %q, want %q", got, want)
	}

	for _, tc := range []struct {
		name, file string
		write      func(t *testing.T)
	}{
		{name: "a missing file", file: filepath.Join(t.TempDir(), "missing")},
		{name: "a blank file", file: file, write: func(t *testing.T) { write(t, " \n") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.write != nil {
				tc.write(t)
			}
			err := stop(t, New(server.URL, "envoy-bearer").StopsAs(tc.file))
			if err == nil || !strings.Contains(err.Error(), "envoy_daemon_token_file") {
				t.Fatalf("DeleteSession with %s = %v, want a failure naming envoy_daemon_token_file", tc.name, err)
			}
			if got := take(); len(got) != 0 {
				t.Fatalf("the stop with %s sent %q, want nothing sent", tc.name, got)
			}
		})
	}
}
