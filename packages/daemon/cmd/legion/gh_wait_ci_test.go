package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
)

func TestGhWaitCIReturnsOnlyMatchingSettlements(t *testing.T) {
	const head = "1234567890abcdef1234567890abcdef12345678"
	const stopped = `{"kind":"checks","repo":"example/repo","number":"42","sha":"1234567890abcdef1234567890abcdef12345678","check_runs":[{"name":"test","id":12,"conclusion":"cancelled"}],"cancelled":{"count":1}}`
	const settled = `{"kind":"checks","repo":"example/repo","number":"42","sha":"1234567890abcdef1234567890abcdef12345678","check_runs":[{"name":"test","id":12,"conclusion":"failure"}],"failed":{"count":1}}`
	for _, test := range []struct {
		name        string
		status      int
		body        string
		wantCode    int
		wantStdout  string
		wantMessage string
	}{
		{"settled", http.StatusOK, settled, 0, settled, ""},
		{"cancelled", http.StatusOK, stopped, 3, stopped, "cancelled"},
		{"wrong head", http.StatusOK, strings.Replace(settled, head, strings.Repeat("a", 40), 1), 1, "", "matching settlement"},
		{"empty response", http.StatusOK, "", 1, "", "matching settlement"},
		{"timeout", http.StatusRequestTimeout, "", 4, "", "timed out"},
		{"lost subscription", http.StatusServiceUnavailable, "", 1, "", "unavailable"},
		{"credential expired", http.StatusUnauthorized, `{"code":"credential_expired","error":"Envoy credentials expired while waiting"}`, 1, "", "Envoy credentials expired"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var requests atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				query := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/v1/github/checks/wait" || query.Get("repo") != "example/repo" || query.Get("pr") != "42" || query.Get("sha") != head || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Errorf("unexpected listener request %s %s", r.Method, r.URL)
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer listener.Close()

			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
				t.Fatal(err)
			}
			gh := filepath.Join(dir, "gh")
			called := filepath.Join(dir, "gh-called")
			if err := os.WriteFile(gh, []byte("#!/bin/sh\ntouch -- \"$WAIT_CI_GH_CALLED\"\nexit 99\n"), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("ENVOY_URL", listener.URL)
			t.Setenv("LEGION_GH_PATH", gh)
			t.Setenv("WAIT_CI_GH_CALLED", called)
			t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
			var stdout, stderr bytes.Buffer
			code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", head, "--timeout", "3s"}, &stdout, &stderr)
			if code != test.wantCode || strings.TrimSpace(stdout.String()) != test.wantStdout || !strings.Contains(stderr.String(), test.wantMessage) || requests.Load() != 1 {
				t.Errorf("exit %d stdout %q stderr %q, %d listener requests; want exit %d stdout %q stderr containing %q and one listener request", code, stdout.String(), stderr.String(), requests.Load(), test.wantCode, test.wantStdout, test.wantMessage)
			}
			if _, err := os.Stat(called); !os.IsNotExist(err) {
				t.Errorf("wait invoked GitHub CLI or its marker could not be checked: %v", err)
			}
		})
	}
}

func TestGhWaitCINeverPassesGitHubActionsIdentityToCredentialHelper(t *testing.T) {
	// Not parallel: sets the command's Envoy URL, PATH and credential environment.
	const sha = "1234567890abcdef1234567890abcdef12345678"
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"kind":"checks","repo":"example/repo","number":"42","sha":%q,"check_runs":[{"name":"build","id":20,"conclusion":"success"}]}`, sha)
	}))
	t.Cleanup(listener.Close)
	identityRequests := atomic.Int32{}
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		identityRequests.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(identity.Close)
	dir := t.TempDir()
	script := "#!/bin/sh\nif [ -n \"$ACTIONS_ID_TOKEN_REQUEST_URL\" ]; then\n  curl -sS \"$ACTIONS_ID_TOKEN_REQUEST_URL\" || exit 98\nfi\nprintf 'Authorization: Bearer fixture\\n'\n"
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("ENVOY_URL", listener.URL)
	t.Setenv("AGENT_SECRETS_MACHINE_IDENTITY", "github-actions")
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_URL", identity.URL)
	t.Setenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN", "fixture")
	var stdout, stderr bytes.Buffer
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", sha, "--timeout", "3s"}, &stdout, &stderr)
	if code != 0 || !strings.Contains(stdout.String(), `"id":20`) || identityRequests.Load() != 0 {
		t.Fatalf("exit %d stdout %q stderr %q, %d identity requests; want an Envoy settlement and zero identity requests", code, &stdout, &stderr, identityRequests.Load())
	}
}

func TestGhWaitCIRejectsGitHubBeforeCredentialOrTransport(t *testing.T) {
	// Not parallel: sets the command's Envoy URL, PATH and default HTTP transport.
	dir := t.TempDir()
	marker := filepath.Join(dir, "credential-called")
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'called\\n' >> \"$WAIT_CI_CREDENTIAL_CALLED\"\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WAIT_CI_CREDENTIAL_CALLED", marker)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := http.DefaultTransport
	transport := &waitRequestRecorder{}
	http.DefaultTransport = transport
	t.Cleanup(func() { http.DefaultTransport = original })
	for _, origin := range []string{
		"https://api.github.com", "https://github.com", "https://API.GITHUB.COM.:443/envoy", "https://api.example.ghe.com",
	} {
		t.Run(origin, func(t *testing.T) {
			t.Setenv("ENVOY_URL", origin)
			var stdout, stderr bytes.Buffer
			before := len(transport.hosts)
			const sha = "1234567890abcdef1234567890abcdef12345678"
			code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", sha, "--timeout", "3s"}, &stdout, &stderr)
			if code != 1 || stdout.Len() != 0 || !strings.Contains(stderr.String(), "ENVOY_URL must name the Envoy listener") {
				t.Errorf("exit %d stdout %q stderr %q, want an invalid Envoy URL error", code, &stdout, &stderr)
			}
			if len(transport.hosts) != before {
				t.Errorf("outbound requests to %v, want none", transport.hosts[before:])
			}
			if _, err := os.Stat(marker); !os.IsNotExist(err) {
				t.Errorf("Envoy credential command ran or its marker could not be checked: %v", err)
			}
		})
	}
}

type waitRequestRecorder struct {
	hosts []string
}

func (r *waitRequestRecorder) RoundTrip(req *http.Request) (*http.Response, error) {
	r.hosts = append(r.hosts, req.URL.Host)
	return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader(""))}, nil
}

// Not parallel: sets the command's Envoy URL and PATH.
func TestGhWaitCIReceivesDeliveryLossAfterItsDeadline(t *testing.T) {
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeout, err := time.ParseDuration(r.URL.Query().Get("timeout"))
		if err != nil {
			t.Errorf("parse the listener's wait timeout: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		reply := time.NewTimer(timeout + 100*time.Millisecond)
		defer reply.Stop()
		select {
		case <-reply.C:
			w.WriteHeader(http.StatusServiceUnavailable)
		case <-r.Context().Done():
		}
	}))
	defer listener.Close()

	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_URL", listener.URL)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	const sha = "1234567890abcdef1234567890abcdef12345678"
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", sha, "--timeout", "500ms"}, &stdout, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "HTTP 503") || stdout.Len() != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q, want exit 1 and the listener's HTTP 503", code, &stdout, &stderr)
	}
}

func TestGhWaitCIRejectsSettlementAfterDeadline(t *testing.T) {
	// Not parallel: sets the command's Envoy URL and PATH.
	const sha = "1234567890abcdef1234567890abcdef12345678"
	var sent atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		timeout, err := time.ParseDuration(r.URL.Query().Get("timeout"))
		if err != nil {
			t.Errorf("parse the listener's wait timeout: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		timer := time.NewTimer(timeout + 125*time.Millisecond)
		defer timer.Stop()
		select {
		case <-timer.C:
			sent.Store(true)
			fmt.Fprintf(w, `{"kind":"checks","repo":"example/repo","number":"42","sha":%q,"check_runs":[{"name":"build","id":20,"conclusion":"success"}]}`, sha)
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(listener.Close)

	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_URL", listener.URL)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	var stdout, stderr bytes.Buffer
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", sha, "--timeout", "500ms"}, &stdout, &stderr)
	if code != 4 || !strings.Contains(stderr.String(), "timed out") || stdout.Len() != 0 || !sent.Load() {
		t.Fatalf("exit %d, stdout %q, stderr %q, listener sent %v; want exit 4 and no settlement", code, &stdout, &stderr, sent.Load())
	}
}

// Not parallel: sets Envoy's URL, PATH, and the default HTTP transport.
func TestGhWaitCIStopsReadingAStalledSettlementAtDeadline(t *testing.T) {
	const sha = "1234567890abcdef1234567890abcdef12345678"
	var sent atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"kind":"checks","repo":"example/repo",`)
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush partial settlement: %v", err)
			return
		}
		sent.Store(true)
		<-r.Context().Done()
	}))
	t.Cleanup(listener.Close)

	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "dispatch"), []byte("#!/bin/sh\nprintf 'Authorization: Bearer fixture\\n'\n"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENVOY_URL", listener.URL)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	original := http.DefaultTransport
	observer := &waitBodyObserver{transport: original}
	http.DefaultTransport = observer
	t.Cleanup(func() { http.DefaultTransport = original })

	var stdout, stderr bytes.Buffer
	start := time.Now()
	code := runGh(t.Context(), []string{"wait-ci", "--repo", "example/repo", "--pr", "42", "--sha", sha, "--timeout", "500ms"}, &stdout, &stderr)
	if code != 4 || stdout.Len() != 0 || !sent.Load() || observer.closedBeforeCancel.Load() || time.Since(start) >= 1500*time.Millisecond {
		t.Fatalf("exit %d after %v, stdout %q, stderr %q, partial body sent %v, response body closed before request cancellation %v; want exit 4 at the deadline and no settlement", code, time.Since(start), &stdout, &stderr, sent.Load(), observer.closedBeforeCancel.Load())
	}
}

type waitBodyObserver struct {
	transport          http.RoundTripper
	closedBeforeCancel atomic.Bool
}

func (o *waitBodyObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	reply, err := o.transport.RoundTrip(req)
	if err == nil {
		reply.Body = observedWaitBody{ReadCloser: reply.Body, request: req.Context(), closedBeforeCancel: &o.closedBeforeCancel}
	}
	return reply, err
}

type observedWaitBody struct {
	io.ReadCloser
	request            context.Context
	closedBeforeCancel *atomic.Bool
}

func (b observedWaitBody) Close() error {
	if b.request.Err() == nil {
		b.closedBeforeCancel.Store(true)
	}
	return b.ReadCloser.Close()
}
