package githubapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// A read that GitHub answers not at all, a timeout or a dropped connection, is 502
// GITHUB_UPSTREAM, whose text says the read failed, with one WARN line that names the read's
// error. An answer kept from an earlier read is not served in GitHub's place, and the failed read
// removes it.
func TestAReadThatFailsWithNoAnswerIsA502AndDropsTheKeptAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		fail http.HandlerFunc
	}{
		{"a timeout", func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-time.After(30 * time.Second):
			}
		}},
		{"a dropped connection", func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				panic(http.ErrAbortHandler)
			}
			_ = conn.Close()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client, fake := newProxyRig(t, githubapp.WithRequestTimeout(500*time.Millisecond))
			now := time.Now()
			cache := clockedCache(&now)
			var failing atomic.Bool
			var status atomic.Int32
			status.Store(http.StatusOK)
			fake.read = func(w http.ResponseWriter, r *http.Request) {
				// While failing, every request fails, so the transport's own retry of a dropped
				// connection fails too.
				if failing.Load() {
					tc.fail(w, r)
					return
				}
				if answer := int(status.Load()); answer != http.StatusOK {
					w.WriteHeader(answer)
					_, _ = fmt.Fprintf(w, `{"message":%q}`, http.StatusText(answer))
					return
				}
				w.Header().Set("ETag", keptETag)
				answering(keptPull)(w, r)
			}
			read := func(path string) *httptest.ResponseRecorder { return cacheRequest(client, cache, path) }

			failing.Store(true)
			failed := captureProxyLog(t)
			got := read("repos/acme/web/pulls/8")
			wantProxyError(t, got, http.StatusBadGateway, "GITHUB_UPSTREAM")
			if _, message := errorBody(t, got); !strings.Contains(message, "failed") {
				t.Errorf("error %q with no kept answer, want words that say the read failed", message)
			}
			if warnings := failed.Lines("level=WARN"); strings.Count(warnings, "\n") != 1 ||
				!strings.Contains(warnings, `msg="dispatch: GitHub proxy read failed"`) ||
				!strings.Contains(warnings, "path=/repos/acme/web/pulls/8") || !strings.Contains(warnings, "error=") {
				t.Errorf("WARN lines %q with no kept answer, want one read-failed line with the path and the read's error", warnings)
			}

			failing.Store(false)
			wantPull(t, read(upstreamPull))
			now = now.Add(30 * time.Second)
			failing.Store(true)
			logged := captureProxyLog(t)
			got = read(upstreamPull)
			wantProxyError(t, got, http.StatusBadGateway, "GITHUB_UPSTREAM")
			if _, message := errorBody(t, got); !strings.Contains(message, "failed") {
				t.Errorf("error %q with an answer kept, want words that say the read failed", message)
			}
			warnings := logged.Lines("level=WARN")
			if strings.Count(warnings, "\n") != 1 || !strings.Contains(warnings, `msg="dispatch: GitHub proxy read failed"`) ||
				!strings.Contains(warnings, "error=") {
				t.Errorf("WARN lines %q, want one read-failed line that names the read's error", warnings)
			}

			// The failed read dropped the kept answer, so the next read asks GitHub without a
			// validator and gets its answer.
			failing.Store(false)
			now = now.Add(10 * time.Second)
			wantPull(t, read(upstreamPull))
		})
	}
}

// A repository whose App installation is suspended is a fact of the request, as one with no
// installation is: 404 GITHUB_APP_NOT_INSTALLED, whose text says the installation is suspended,
// answered with no new installation lookup for proxyAbsentWindow and looked up again after it.
func TestASuspendedInstallationIsA404GitHubAppNotInstalledAndRemembered(t *testing.T) {
	var lookups atomic.Int32
	base := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/frozen/installation" {
			lookups.Add(1)
			_, _ = fmt.Fprint(w, `{"id":12,"app_slug":"envoy","permissions":{"pull_requests":"read","checks":"read"},"suspended_at":"2026-12-01T00:00:00Z"}`)
			return
		}
		t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}})
	_, pemText := githubtest.Key(t)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.proxy", PEM: pemText}, base)
	if err != nil {
		t.Fatalf("githubapp.New: %v", err)
	}
	now := time.Now()
	cache := clockedCache(&now)
	read := func() *httptest.ResponseRecorder {
		t.Helper()
		got := cacheRequest(client, cache, "repos/acme/frozen/pulls/1")
		wantProxyError(t, got, http.StatusNotFound, "GITHUB_APP_NOT_INSTALLED")
		return got
	}
	if _, message := errorBody(t, read()); !strings.Contains(message, "suspended") {
		t.Errorf("error %q, want words that say the installation is suspended", message)
	}
	now = now.Add(proxyAbsentWindow / 2)
	read()
	if got := lookups.Load(); got != 1 {
		t.Errorf("two reads inside the window made %d installation lookups, want 1", got)
	}
	now = now.Add(proxyAbsentWindow / 2)
	read()
	if got := lookups.Load(); got != 2 {
		t.Errorf("the read after the window made %d installation lookups in all, want 2", got)
	}
}
