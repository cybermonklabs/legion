package main

import (
	"crypto/tls"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/githubtest"
)

type redirectRecord struct {
	mu   sync.Mutex
	seen []string
}

func (r *redirectRecord) add(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seen = append(r.seen, line)
}

func (r *redirectRecord) lines() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.seen)
}

func TestCodegraphAppReadFollowsNoRedirectToAnotherOrigin(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	repository := fmt.Sprintf(`{"id":%d,"full_name":"example/sandbox","private":true,"default_branch":"main"}`, airlockTestRepoID)
	for _, row := range []struct {
		name, redirected string
		sameOrigin       bool
	}{
		{name: "installation", redirected: "/repos/example/sandbox/installation"},
		{name: "repository", redirected: "/repos/example/sandbox"},
		{name: "branch", redirected: "/repos/example/sandbox/git/ref/heads/main"},
		{name: "same-origin repository", redirected: "/repos/example/sandbox", sameOrigin: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			var other redirectRecord
			elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				other.add(r.Method + " " + r.URL.Path + " authorization=" + r.Header.Get("Authorization"))
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, repository)
			}))
			t.Cleanup(elsewhere.Close)
			var api *httptest.Server
			api = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch {
				case r.URL.Path == row.redirected:
					target := elsewhere.URL
					if row.sameOrigin {
						target = api.URL
					}
					http.Redirect(w, r, target+"/repositories/"+fmt.Sprint(airlockTestRepoID), http.StatusFound)
				case r.URL.Path == "/repos/example/sandbox/installation":
					_, _ = io.WriteString(w, `{"id":7,"account":{"login":"example"},"permissions":{"contents":"read","metadata":"read"}}`)
				case r.Method == http.MethodPost && r.URL.Path == "/app/installations/7/access_tokens":
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"token":%q,"expires_at":%q}`, rig.token, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
				case r.URL.Path == "/repos/example/sandbox" || r.URL.Path == "/repositories/"+fmt.Sprint(airlockTestRepoID):
					_, _ = io.WriteString(w, repository)
				case r.URL.Path == "/repos/example/sandbox/git/ref/heads/main":
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, rig.pinned)
				default:
					http.NotFound(w, r)
				}
			}))
			t.Cleanup(api.Close)
			settings := rig.settings(t)
			for _, name := range []string{"GITHUB_READ_BROKER_PROFILES", "GITHUB_READ_BROKER_SERVICE"} {
				delete(settings, codegraphSetting+name)
			}
			boot := resolveWith(t, settings)
			boot.GitHubAPIBase = api.URL
			reads, err := newCodegraphGitHub(boot, &auth.AppConfig{ClientID: "Iv1.example", PEM: pem})
			if err != nil || reads.app == nil {
				t.Fatalf("the scheduler's App client: %v", err)
			}
			backend := &codegraphBackend{config: boot.Codegraph, github: reads.app, githubURL: api.URL}
			head, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID))
			if row.sameOrigin {
				if err != nil || head != rig.pinned {
					t.Fatalf("Head after a same-origin redirect = %q, %v; want the pinned commit", head, err)
				}
				return
			}
			if err == nil || head != "" {
				t.Errorf("Head after a redirect of %s to another origin = %q, %v; want an error", row.redirected, head, err)
			}
			if seen := other.lines(); len(seen) != 0 {
				t.Errorf("the other origin received %q; want no request", seen)
			}
		})
	}
}

// tunnelProxy opens each CONNECT as the airlock does and hands each request in the tunnel to
// serve with the tunnel's host.
func tunnelProxy(t *testing.T, rig *airlockRig, connects *redirectRecord, serve func(host string, w http.ResponseWriter, r *http.Request)) *httptest.Server {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		host, _, err := net.SplitHostPort(req.Host)
		if req.Method != http.MethodConnect || err != nil {
			http.Error(w, "CONNECT only", http.StatusMethodNotAllowed)
			return
		}
		connects.add(host)
		leaf, _, err := rig.authority.Leaf([]string{host})
		if err != nil {
			http.Error(w, "no certificate", http.StatusInternalServerError)
			return
		}
		conn, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		if _, err := buffered.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || buffered.Flush() != nil {
			return
		}
		tunnel := tls.Server(conn, &tls.Config{Certificates: []tls.Certificate{*leaf}, MinVersion: tls.VersionTLS12})
		closed := make(chan struct{})
		var once sync.Once
		server := &http.Server{
			ErrorLog: log.New(io.Discard, "", 0),
			ConnState: func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed || state == http.StateHijacked {
					once.Do(func() { close(closed) })
				}
			},
			Handler: http.HandlerFunc(func(w http.ResponseWriter, inner *http.Request) { serve(host, w, inner) }),
		}
		_ = server.Serve(&airlockTunnel{conn: tunnel, closed: closed})
	}))
	t.Cleanup(proxy.Close)
	return proxy
}

func TestCodegraphAirlockReadFollowsNoRedirectToAnotherOrigin(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, location string
		sameOrigin     bool
	}{
		{name: "to the Git host", location: "https://" + airlockTestGitHost + "/example/sandbox.git/info/refs?service=git-upload-pack"},
		{name: "same origin", sameOrigin: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAirlockRig(t)
			location := row.location
			if row.sameOrigin {
				// The API base carries the rig's port, so the same origin is that host and port.
				location = "https://" + net.JoinHostPort(airlockTestAPIHost, rig.directPort) + fmt.Sprintf("/repositories/%d", airlockTestRepoID)
			}
			var connects, requests redirectRecord
			proxy := tunnelProxy(t, rig, &connects, func(host string, w http.ResponseWriter, r *http.Request) {
				requests.add(host + " " + r.Method + " " + r.URL.Path)
				w.Header().Set("Content-Type", "application/json")
				switch {
				case host != airlockTestAPIHost:
					_, _ = io.WriteString(w, "001e# service=git-upload-pack\n0000")
				case r.URL.Path == "/repos/example/sandbox":
					http.Redirect(w, r, location, http.StatusFound)
				case r.URL.Path == fmt.Sprintf("/repositories/%d", airlockTestRepoID):
					_, _ = fmt.Fprintf(w, `{"id":%d,"full_name":"example/sandbox","private":true,"default_branch":"main"}`, airlockTestRepoID)
				case r.URL.Path == "/repos/example/sandbox/git/ref/heads/main":
					_, _ = fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q,"type":"commit"}}`, rig.pinned)
				default:
					http.NotFound(w, r)
				}
			})
			settings := rig.settings(t)
			settings["DISPATCH_BROKER_PROXY_URL"] = proxy.URL
			backend := rig.backend(t, settings)
			head, err := backend.Head(t.Context(), airlockSource(airlockTestListed, airlockTestRepoID))
			if row.sameOrigin {
				if err != nil || head != rig.pinned {
					t.Fatalf("Head after a same-origin redirect = %q, %v; want the pinned commit", head, err)
				}
				return
			}
			if err == nil || head != "" {
				t.Errorf("Head after a redirect to %s = %q, %v; want an error", row.location, head, err)
			}
			if seen := requests.lines(); slices.ContainsFunc(seen, func(line string) bool { return strings.HasPrefix(line, airlockTestGitHost+" ") }) ||
				slices.Contains(connects.lines(), airlockTestGitHost) {
				t.Errorf("the redirect reached %s: tunnels %q, requests %q", airlockTestGitHost, connects.lines(), seen)
			}
		})
	}
}
