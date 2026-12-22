//go:build e2e

package daemon

import (
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The graph and its ancestry stay in doneByChecksGitHub. This proof keeps its own token-mode
// boot handlers and API-only host policy, sharing just the certificate and CONNECT relay with
// deliveryRankProof.baseGitHub, whose backend serves real Git and one fixed head.
func (f *reasonFixture) githubTLS(dir string) (string, string) {
	t := f.t
	cert, pem := githubFixtureCert(t)
	ca := filepath.Join(dir, "github.pem")
	reasonWrite(t, ca, pem)
	upstream, err := url.Parse(f.graph.url)
	if err != nil {
		t.Fatal(err)
	}
	graph := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/graphql":
			var body struct {
				Query string `json:"query"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				http.Error(w, "invalid fixture GraphQL request", 400)
				t.Error(err)
				return
			}
			if !strings.Contains(body.Query, "viewer") {
				http.Error(w, "unexpected fixture GraphQL operation", 400)
				t.Errorf("unplanned GraphQL: %s", body.Query)
				return
			}
			role := "implement"
			if strings.Contains(r.Header.Get("Authorization"), "ghs_review") {
				role = "review"
			}
			fmt.Fprintf(w, `{"data":{"viewer":{"login":"legion-%s[bot]"},"repository":null}}`, role)
		case "/apps/legion-implement":
			fmt.Fprint(w, `{"id":1,"slug":"legion-implement"}`)
		case "/apps/legion-review":
			fmt.Fprint(w, `{"id":2,"slug":"legion-review"}`)
		case "/users/legion-implement[bot]", "/users/legion-review[bot]":
			fmt.Fprint(w, `{"id":42}`)
		case "/rate_limit":
			fmt.Fprint(w, `{"resources":{"core":{"limit":5000,"remaining":4999},"graphql":{"limit":5000,"remaining":4999}}}`)
		default:
			graph.ServeHTTP(w, r)
		}
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{cert}}
	server.StartTLS()
	t.Cleanup(server.Close)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "api.github.com:443" {
			http.Error(w, "only the fixture GitHub API is available", http.StatusBadGateway)
			t.Errorf("refused unplanned external address: %s %s", r.Method, r.Host)
			return
		}
		relayConnect(w, server.Listener.Addr().String(), "fixture GitHub is unavailable")
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL, ca
}

// This failure belongs to the separate ci_check fixture only. Dispatch still serves the real
// results route and computes its unknown/read_failed mapping from GitHub's failed read.
func (f *reasonFixture) dispatchGitHub() string {
	t := f.t
	upstream, err := url.Parse(f.graph.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			const body = `{"message":"isolated fixture refuses the check-run read"}`
			reasonJSON(t, filepath.Join(f.evidence, "failed-github-read.json"), map[string]any{"method": r.Method, "route": r.URL.RequestURI(), "status": 503, "body": body})
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(503)
			_, _ = io.WriteString(w, body)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	return server.URL
}

func (f *reasonFixture) captureBoundaryResponses() {
	f.t.Helper()
	f.gate.check(f.t)
	// End this case's daemon BEFORE additional isolated inputs spend time at Dispatch.
	// Dependencies remain available until the shared-file stop/stopped handshake completes.
	f.stopDaemon()
	original := f.key
	defer func() { f.key = original }()
	var issue createdIssue
	f.person("POST", "/api/v1/issues", map[string]string{"project": f.project, "title": "Isolated conflicting and unread check inputs"}, 201, &issue)
	f.key = issue.Key
	verification := "# Verification\n\n:::check{#c-conflict surface=\"cli\" when=\"default_branch\" run=\"fixture conflict\"}\nThe recorded answers conflict.\n:::\n\n:::check{#c-failed surface=\"cli\" when=\"before_merge\" ci_check=\"fixture-read-fails\" negative_control=\"The unavailable check-run API cannot establish a pass.\"}\nThe check-run read fails.\n:::\n"
	f.person("POST", "/api/v1/issues/"+f.key+"/artifacts", map[string]string{"name": "verification.md", "content": verification}, 201, nil)
	const head = "ffffffffff" + "ffffffffff" + "ffffffffff" + "ffffffffff"
	f.graph.open(99, claim.IssueBranch(f.key), head)
	pass := f.result("c-conflict", "pass", head)
	fail := f.result("c-conflict", "fail", head)
	status, data := f.request("GET", "/api/v1/issues/"+f.key+"/results?at="+head, nil, true)
	reasonWrite(f.t, filepath.Join(f.evidence, "boundary-response.json"), data)
	if status != 200 {
		f.t.Fatalf("isolated boundary results HTTP %d: %s", status, data)
	}
	var got dispatch.IssueResults
	if err := json.Unmarshal(data, &got); err != nil {
		f.t.Fatal(err)
	}
	conflict := f.block(got, "c-conflict").PassStands
	failed := f.block(got, "c-failed").PassStands
	if conflict.Answer != "unknown" || conflict.Reason != "pass_and_fail" || !slices.Contains(conflict.Results, pass) || !slices.Contains(conflict.Results, fail) {
		f.t.Fatalf("real Dispatch did not compute the isolated conflict: %+v", conflict)
	}
	if failed.Answer != "unknown" || failed.Reason != "read_failed" {
		f.t.Fatalf("real Dispatch did not compute the failed check-run read: %+v", failed)
	}
	reasonOutput(f.t, filepath.Join(f.evidence, "failed-github-read.json"), nil)
	reasonJSON(f.t, filepath.Join(f.evidence, "boundary-inputs.json"), map[string]any{"issue": f.key, "at": head, "pass": pass, "fail": fail, "route": "GET /api/v1/issues/" + f.key + "/results?at=" + head})
}
