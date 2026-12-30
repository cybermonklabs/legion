package main

import (
	"bytes"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestAgentGhOwnerRouteKeepsMainRequestCounts(t *testing.T) {
	t.Parallel()
	const (
		host          = "api.github.com"
		sessionMarker = "github-session-fixture-marker"
		ownerMarker   = "X-Legion-GitHub-Owner-Route"
		ownerAuth     = "token ghs_acme_write"
		cipherAuth    = "token ghs_cipher_stored"
		reply         = `{"source":"fixture GitHub"}`
		archiveHost   = "codeload.github.com"
		archiveURI    = "/acme/widgets/legacy.tar.gz/main"
	)
	for _, row := range []struct {
		name, method, path, body   string
		args                       []string
		named, oversized, redirect bool
	}{
		{
			name: "gh pr comment by node id", method: http.MethodPost, path: "/graphql",
			body: `{"query":"mutation AddComment($input:AddCommentInput!){addComment(input:$input){clientMutationId}}","variables":{"input":{"subjectId":"PR_kwDOcT-zys4AAAAB","body":"fixture"}}}`,
			args: []string{"pr", "comment", "1", "-R", "acme/widgets", "--body", "fixture"},
		},
		{
			name: "gh pr review by node id", method: http.MethodPost, path: "/graphql",
			body: `{"query":"mutation AddPullRequestReview($input:AddPullRequestReviewInput!){addPullRequestReview(input:$input){clientMutationId}}","variables":{"input":{"pullRequestId":"PR_kwDOcT-zys4AAAAB","event":"APPROVE"}}}`,
			args: []string{"pr", "review", "1", "-R", "acme/widgets", "--approve"},
		},
		{
			name: "gh pr edit by node id", method: http.MethodPost, path: "/graphql",
			body: `{"query":"mutation UpdatePullRequest($input:UpdatePullRequestInput!){updatePullRequest(input:$input){clientMutationId}}","variables":{"input":{"pullRequestId":"PR_kwDOcT-zys4AAAAB","title":"fixture"}}}`,
			args: []string{"pr", "edit", "1", "-R", "acme/widgets", "--title", "fixture"},
		},
		{name: "REST numeric id", method: http.MethodGet, path: "/repositories/1900000202", args: []string{"api", "repos/acme/widgets"}},
		{
			name: "REST numeric id archive redirect", method: http.MethodGet, path: "/repositories/1900000202/tarball/main",
			args: []string{"api", "repos/acme/widgets/tarball/main"}, redirect: true,
		},
		{
			name: "REST write by numeric id", method: http.MethodPost, path: "/repositories/1900000202/issues",
			body: `{"title":"fixture"}`, args: []string{"api", "repos/acme/widgets/issues", "-f", "title=fixture"},
		},
		{name: "gh api rate_limit", method: http.MethodGet, path: "/rate_limit", args: []string{"api", "rate_limit"}},
		{
			name: "GraphQL viewer", method: http.MethodPost, path: "/graphql", body: `{"query":"{viewer{login}}"}`,
			args: []string{"api", "graphql", "-f", "query={viewer{login}}"},
		},
		{
			name: "REST owner and repository", method: http.MethodGet, path: "/repos/acme/widgets/commits/main",
			args: []string{"api", "repos/acme/widgets/commits/main"}, named: true,
		},
		{
			name: "oversized REST write", method: http.MethodPost, path: "/repositories/1900000202/issues",
			body: `{"body":"` + strings.Repeat("x", (1<<20)) + `"}`, oversized: true,
			args: []string{"api", "repos/acme/widgets/issues", "--method", "POST"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			env, upstream := ghRelayRig(t)
			if strings.HasPrefix(row.path, "/repositories/") {
				refused := ghRelayRun(t, env, "api", strings.TrimPrefix(row.path, "/"))
				if sent := upstream.relayTake(); refused.code != 2 || !strings.Contains(refused.stderr, "names a repository by its id") || len(sent) != 0 {
					t.Fatalf("literal numeric CLI endpoint: exit %d, %d requests, stderr %q; want the argument refusal before any HTTP request", refused.code, len(sent), refused.stderr)
				}
			}
			requests := []ghRelayRequest{{Method: row.method, Host: host, URI: row.path, Body: row.body}}
			if row.redirect {
				upstream.relayReplies(host, row.method, row.path, ghRelayReply{
					Status: http.StatusFound, Headers: http.Header{"Location": {"https://" + archiveHost + archiveURI}},
				})
				upstream.relayReplies(archiveHost, http.MethodGet, archiveURI, ghRelayReply{Body: reply})
				requests = append(requests, ghRelayRequest{Method: http.MethodGet, Host: archiveHost, URI: archiveURI, Headers: http.Header{"Authorization": {""}}})
			} else {
				upstream.relayReplies(host, row.method, row.path, ghRelayReply{Body: reply})
			}
			ghRelaySetRequests(t, env, requests...)
			count := func(requests []ghRelayCapturedRequest) (charged, total int) {
				for _, request := range requests {
					if request.host == host && request.uri != "/rate_limit" {
						charged++
					}
				}
				return charged, len(requests)
			}
			match := func(sent []ghRelayCapturedRequest, firstAuth string) bool {
				if len(sent) != len(requests) {
					return false
				}
				for i, spec := range requests {
					auth := firstAuth
					if i != 0 {
						auth = spec.Headers.Get("Authorization")
					}
					got := sent[i]
					if got.host != spec.Host || got.method != spec.Method || got.uri != spec.URI || got.body != spec.Body || got.auth != auth {
						return false
					}
				}
				return true
			}
			main := ghRelayRun(t, env, row.args...)
			baseline := upstream.relayTake()
			if main.code != 0 || main.stdout != reply || !match(baseline, ownerAuth) {
				t.Fatalf("main's owner route: exit %d, %d requests, stderr %q; want success and %d original requests", main.code, len(baseline), main.stderr, len(requests))
			}
			mainCharged, mainTotal := count(baseline)
			t.Logf("Owner route GitHub requests (charged/total) %d/%d", mainCharged, mainTotal)

			t.Run("role session", func(t *testing.T) {
				dir, err := os.MkdirTemp("/tmp", "legion-cipher-test-")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(dir) })
				env["LEGION_GH_CIPHER_DIR"] = dir
				env["GH_STANDIN_RELAY_LEGACY_MARKER"] = dir + ".legacy"
				t.Cleanup(func() { _ = os.Remove(dir + ".legacy") })
				if err := os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte("github.com:\n    user: x-access-token\n    oauth_token: "+sessionMarker+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				listener, err := net.Listen("unix", filepath.Join(dir, "github.sock"))
				if err != nil {
					t.Fatal(err)
				}
				cipherUpstream, err := ghRelayFixtureTransport("", upstream.url, upstream.caFile)
				if err != nil {
					t.Fatal(err)
				}
				defer cipherUpstream.CloseIdleConnections()
				var cipherCalls atomic.Int32
				server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
					cipherCalls.Add(1)
					raw, err := io.ReadAll(req.Body)
					if err != nil || req.Method != row.method || req.RequestURI != row.path || req.Host != host ||
						string(raw) != row.body || req.Header.Get("Authorization") != "Bearer "+sessionMarker {
						t.Error("the role socket received a changed method, path, credential or body")
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					if !row.named {
						w.Header().Set(ownerMarker, "1")
						http.Error(w, "fixture broker routing refusal", http.StatusBadRequest)
						return
					}
					out, err := http.NewRequestWithContext(req.Context(), req.Method, "https://"+req.Host+req.RequestURI, bytes.NewReader(raw))
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusInternalServerError)
						return
					}
					out.Header.Set("Authorization", cipherAuth)
					res, err := cipherUpstream.RoundTrip(out)
					if err != nil {
						t.Error(err)
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					defer res.Body.Close()
					w.WriteHeader(res.StatusCode)
					_, _ = io.Copy(w, res.Body)
				})}
				t.Cleanup(func() { _ = server.Close() })
				go func() { _ = server.Serve(listener) }()

				head := ghRelayRun(t, env, row.args...)
				sent := upstream.relayTake()
				headCharged, headTotal := count(sent)
				t.Logf("GitHub requests (charged/total) main %d/%d, head %d/%d", mainCharged, mainTotal, headCharged, headTotal)
				if headCharged > mainCharged || headTotal > mainTotal {
					t.Errorf("head exceeds main's GitHub request counts")
				}
				wantAuth, wantCipher := ownerAuth, int32(1)
				if row.named {
					wantAuth = cipherAuth
				}
				if row.oversized {
					wantCipher = 0
				}
				if head.code != 0 || head.stdout != main.stdout || !match(sent, wantAuth) {
					t.Errorf("head: exit %d, %d GitHub requests, stderr %q; want main's successful answer and %d original requests", head.code, len(sent), head.stderr, len(requests))
				}
				if got := cipherCalls.Load(); got != wantCipher {
					t.Errorf("role socket saw %d requests, want %d", got, wantCipher)
				}
			})
		})
	}
}
