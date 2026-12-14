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

func TestTheCleanStopPresentsTheDaemonsOwnToken(t *testing.T) {
	for _, mode := range []string{"shared", "broker"} {
		t.Run(mode, func(t *testing.T) {
			testCleanStopDaemonToken(t, mode)
		})
	}
}

func testCleanStopDaemonToken(t *testing.T, mode string) {
	t.Helper()
	var mu sync.Mutex
	var heard []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		heard = append(heard, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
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
	base := "Bearer envoy-bearer"
	newPublisher := func() *HTTPPublisher {
		return New(server.URL, "envoy-bearer")
	}
	if mode == "broker" {
		base = "DPoP daemon-broker"
		newPublisher = func() *HTTPPublisher {
			return NewWithTransport(server.URL, presentingTransport{authorization: base})
		}
	}
	publisher := newPublisher().StopsAs(file)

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
	if got, want := take(), []string{"POST /v1/messages/publish " + base}; !slices.Equal(got, want) {
		t.Fatalf("the publish sent %q, want %q", got, want)
	}

	if err := stop(t, newPublisher().StopsAs("")); err != nil {
		t.Fatalf("DeleteSession with no daemon token file: %v", err)
	}
	if got, want := take(), []string{"DELETE /v1/sessions/ses_implementer " + base}; !slices.Equal(got, want) {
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
			err := stop(t, newPublisher().StopsAs(tc.file))
			if err == nil || !strings.Contains(err.Error(), "envoy_daemon_token_file") {
				t.Fatalf("DeleteSession with %s = %v, want a failure naming envoy_daemon_token_file", tc.name, err)
			}
			if got := take(); len(got) != 0 {
				t.Fatalf("the stop with %s sent %q, want nothing sent", tc.name, got)
			}
		})
	}
}
