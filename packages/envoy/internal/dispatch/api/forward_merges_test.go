package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type forwardMergeGitHubOptions struct {
	baseSHA             string
	mintedToken         string
	missingInstallation bool
	missingBranch       bool
	gitHubMergeable     bool
	// requests, when set, counts every GitHub request, including installation and token reads.
	requests *atomic.Int32
}

func forwardMergeGitHub(t *testing.T, opts forwardMergeGitHubOptions) (string, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var branchReads atomic.Int32
	var pullsReads atomic.Int32
	upstream := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if opts.requests != nil {
			opts.requests.Add(1)
		}
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/installation":
			if opts.missingInstallation {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","metadata":"read"}}`)
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/77/access_tokens":
			var req struct {
				RepositoryIDs []int64           `json:"repository_ids"`
				Permissions   map[string]string `json:"permissions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode access token request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusCreated)
			expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
			if len(req.RepositoryIDs) == 0 {
				fmt.Fprintf(w, `{"token":"ghs_install_read","expires_at":%q,"permissions":{"contents":"read","metadata":"read"}}`, expires)
				return
			}
			fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":11,"full_name":"acme/widgets"}]}`,
				opts.mintedToken, expires)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets":
			fmt.Fprint(w, `{"id":11,"full_name":"acme/widgets"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/git/ref/heads/main":
			branchReads.Add(1)
			if got := r.Header.Get("Authorization"); got != "Bearer "+opts.mintedToken {
				t.Errorf("branch read used Authorization %q, want minted repository contents token", got)
			}
			if opts.missingBranch {
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
				return
			}
			fmt.Fprintf(w, `{"ref":"refs/heads/main","object":{"sha":%q}}`, opts.baseSHA)
		case strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/pulls"):
			pullsReads.Add(1)
			fmt.Fprintf(w, `{"number":42,"mergeable":%t}`, opts.gitHubMergeable)
		default:
			t.Errorf("unexpected GitHub request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}})
	return upstream, &branchReads, &pullsReads
}

func forwardMergeTestServer(t *testing.T, githubURL string, worker *conflicts.Client, withApp bool) http.Handler {
	t.Helper()
	opts := testServerOptions{
		githubAPIBase:  githubURL,
		conflictWorker: worker,
	}
	if withApp {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			t.Fatalf("generate fixture key: %v", err)
		}
		pemText := string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))
		opts.app = &auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}
	}
	handler, _, _ := newTestServer(t, opts)
	return handler
}

func forwardMergePath(owner, repo, base, from, to string) string {
	query := url.Values{"base": {base}, "from": {from}, "to": {to}}
	return "/api/v2/repositories/" + owner + "/" + repo + "/forward-merge?" + query.Encode()
}

func TestTheForwardMergeReadAnswersFromTheConflictWorker(t *testing.T) {
	t.Parallel()
	const (
		baseSHA        = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		approvedFrom   = "1111111111111111111111111111111111111111"
		newTo          = "2222222222222222222222222222222222222222"
		conflictCommit = "3333333333333333333333333333333333333333"
		mintedToken    = "ghs_secret_scoped_contents_token"
	)

	t.Run("clean worker verdict contradicts GitHub unmergeable and sends resolved base SHA", func(t *testing.T) {
		t.Parallel()
		githubURL, branchReads, pullsReads := forwardMergeGitHub(t, forwardMergeGitHubOptions{
			baseSHA:         baseSHA,
			mintedToken:     mintedToken,
			gitHubMergeable: false,
		})
		var mu sync.Mutex
		var gotReq conflicts.ForwardMergeRequest
		var workerCalls atomic.Int32
		worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			workerCalls.Add(1)
			if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" {
				t.Errorf("worker request = %s %s, want POST /v1/forward-merges", r.Method, r.URL.Path)
				w.WriteHeader(http.StatusNotFound)
				return
			}
			var req conflicts.ForwardMergeRequest
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Errorf("decode worker request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			mu.Lock()
			gotReq = req
			mu.Unlock()
			if !resultCommitSHA.MatchString(req.Base) {
				http.Error(w, "base is not a full commit SHA (40 lowercase hex digits)", http.StatusBadRequest)
				return
			}
			if len(req.Pairs) != 1 {
				http.Error(w, "expected one pair", http.StatusBadRequest)
				return
			}
			_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
				Pair:             req.Pairs[0],
				ForwardMergeOnly: true,
				ConflictMerges:   []string{},
			}}})
		}))
		testcleanup.Add(t, worker.Close)

		handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
		response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), mintedToken) {
			t.Fatalf("response leaked minted token: %s", response.Body.String())
		}
		got := decodeStrict[forwardMergesResponse](t, response)
		if !got.Read || got.Base != baseSHA || got.From != approvedFrom || got.To != newTo ||
			!got.ForwardMergeOnly || got.ConflictMerges == nil || len(got.ConflictMerges) != 0 || got.Reason != "" {
			t.Errorf("answer = %+v, want read=true base=%s clean empty inventory", got, baseSHA)
		}
		mu.Lock()
		req := gotReq
		mu.Unlock()
		if req.Repo != "acme/widgets" || req.FetchToken != mintedToken || req.Base != baseSHA ||
			!slices.Equal(req.Pairs, []conflicts.ForwardMergePair{{From: approvedFrom, To: newTo}}) {
			t.Fatalf("worker request = %+v, want repo acme/widgets, resolved base %s, minted token and pair", req, baseSHA)
		}
		if branchReads.Load() != 1 || pullsReads.Load() != 0 || workerCalls.Load() != 1 {
			t.Fatalf("counts: branchReads=%d pullsReads=%d workerCalls=%d, want 1, 0, 1",
				branchReads.Load(), pullsReads.Load(), workerCalls.Load())
		}
	})

	t.Run("valid false and contradictory flag with conflicts preserve worker verdict", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name      string
			only      bool
			conflicts []string
		}{
			{name: "valid false with named conflicts", only: false, conflicts: []string{conflictCommit}},
			{name: "valid false with empty conflict list", only: false, conflicts: []string{}},
			{name: "contradictory true flag with named conflicts", only: true, conflicts: []string{conflictCommit}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
					baseSHA:         baseSHA,
					mintedToken:     mintedToken,
					gitHubMergeable: true,
				})
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					workerCalls.Add(1)
					var req conflicts.ForwardMergeRequest
					if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
						t.Errorf("decode worker request: %v", err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
						Pair:             req.Pairs[0],
						ForwardMergeOnly: tc.only,
						ConflictMerges:   tc.conflicts,
					}}})
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
				response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				got := decodeStrict[forwardMergesResponse](t, response)
				if !got.Read || got.Base != baseSHA || got.From != approvedFrom || got.To != newTo ||
					got.ForwardMergeOnly != tc.only || got.ConflictMerges == nil || !slices.Equal(got.ConflictMerges, tc.conflicts) || got.Reason != "" {
					t.Fatalf("answer = %+v, want read=true only=%t conflicts=%v", got, tc.only, tc.conflicts)
				}
				if workerCalls.Load() != 1 {
					t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
				}
			})
		}
	})

	t.Run("worker timeout is not read with one worker request and no retry", func(t *testing.T) {
		t.Parallel()
		githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
			baseSHA:     baseSHA,
			mintedToken: mintedToken,
		})
		var workerCalls atomic.Int32
		transport := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			attempt := workerCalls.Add(1)
			var req conflicts.ForwardMergeRequest
			if r.Body != nil {
				_ = json.NewDecoder(r.Body).Decode(&req)
				_ = r.Body.Close()
			}
			if attempt == 1 {
				return nil, context.DeadlineExceeded
			}
			// A faulty retry would receive a clean answer on attempt 2+.
			pair := conflicts.ForwardMergePair{From: approvedFrom, To: newTo}
			if len(req.Pairs) > 0 {
				pair = req.Pairs[0]
			}
			body, err := json.Marshal(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
				Pair:             pair,
				ForwardMergeOnly: true,
				ConflictMerges:   []string{},
			}}})
			if err != nil {
				return nil, err
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(body)),
				Request:    r,
			}, nil
		})

		timeoutClient := conflicts.NewClient("http://conflict-worker.invalid", &http.Client{Transport: transport})
		handler := forwardMergeTestServer(t, githubURL, timeoutClient, true)
		response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		if strings.Contains(response.Body.String(), mintedToken) {
			t.Fatalf("timeout response leaked minted token: %s", response.Body.String())
		}
		got := decodeStrict[forwardMergesResponse](t, response)
		if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" || got.Base != baseSHA {
			t.Fatalf("timeout answer = %+v, want read=false with reason and base=%s", got, baseSHA)
		}
		if workerCalls.Load() != 1 {
			t.Fatalf("workerCalls = %d, want 1 (no retry on timeout)", workerCalls.Load())
		}
	})

	t.Run("missing App access or unreadable repository is not read", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			withApp bool
			opts    forwardMergeGitHubOptions
		}{
			{name: "no App key configured", withApp: false},
			{name: "App not installed on repository", withApp: true, opts: forwardMergeGitHubOptions{baseSHA: baseSHA, mintedToken: mintedToken, missingInstallation: true}},
			{name: "base branch missing", withApp: true, opts: forwardMergeGitHubOptions{baseSHA: baseSHA, mintedToken: mintedToken, missingBranch: true}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, tc.opts)
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					workerCalls.Add(1)
					w.WriteHeader(http.StatusInternalServerError)
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), tc.withApp)
				response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				if strings.Contains(response.Body.String(), mintedToken) {
					t.Fatalf("access error leaked minted token: %s", response.Body.String())
				}
				got := decodeStrict[forwardMergesResponse](t, response)
				if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" {
					t.Fatalf("access error answer = %+v, want read=false with reason", got)
				}
				if workerCalls.Load() != 0 {
					t.Fatalf("workerCalls = %d, want 0 when access or branch resolution fails", workerCalls.Load())
				}
			})
		}
	})

	t.Run("per-answer worker Error and old-worker omitted inventory are not read", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body string
		}{
			{
				name: "per-answer worker Error",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"error":"git fetch failed using %s"}]}`, approvedFrom, newTo, mintedToken),
			},
			{
				name: "per-answer worker Error crossing the reason bound",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"error":%q}]}`, approvedFrom, newTo,
					strings.Repeat("x", gitHubReasonBytes-len(mintedToken)/2)+mintedToken+strings.Repeat("y", 64)),
			},
			{
				name: "old worker omitting conflict_merges",
				body: fmt.Sprintf(`{"answers":[{"pair":{"from":%q,"to":%q},"forward_merge_only":true}]}`, approvedFrom, newTo),
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
					baseSHA:     baseSHA,
					mintedToken: mintedToken,
				})
				var workerCalls atomic.Int32
				worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					workerCalls.Add(1)
					w.Header().Set("Content-Type", "application/json")
					fmt.Fprint(w, tc.body)
				}))
				testcleanup.Add(t, worker.Close)

				handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, nil), true)
				response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil, "agent-token")
				if response.Code != http.StatusOK {
					t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
				}
				if strings.Contains(response.Body.String(), mintedToken) {
					t.Fatalf("worker error leaked minted token: %s", response.Body.String())
				}
				got := decodeStrict[forwardMergesResponse](t, response)
				if strings.Contains(got.Reason, mintedToken[:len(mintedToken)/2]) {
					t.Fatal("structured worker Error exposed a credential fragment at the reason bound")
				}
				if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Reason == "" || got.Base != baseSHA {
					t.Fatalf("%s answer = %+v, want read=false with reason and base=%s", tc.name, got, baseSHA)
				}
				if workerCalls.Load() != 1 {
					t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
				}
			})
		}
	})

	t.Run("unauthenticated and invalid input follow route conventions", func(t *testing.T) {
		t.Parallel()
		handler := forwardMergeTestServer(t, "", nil, false)

		unauth := httptest.NewRecorder()
		handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodGet, forwardMergePath("acme", "widgets", "main", approvedFrom, newTo), nil))
		if unauth.Code != http.StatusUnauthorized {
			t.Fatalf("unauthenticated status=%d body=%s, want 401", unauth.Code, unauth.Body.String())
		}

		badRepo := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", ".git", "main", approvedFrom, newTo), nil, "agent-token")
		if code, _ := refusalOf(t, badRepo); badRepo.Code != http.StatusBadRequest || code != "INVALID_REPOSITORY" {
			t.Fatalf("bad repo status=%d body=%s, want 400 INVALID_REPOSITORY", badRepo.Code, badRepo.Body.String())
		}

		for _, target := range []string{
			forwardMergePath("acme", "widgets", "", approvedFrom, newTo),
			forwardMergePath("acme", "widgets", "main", "not-a-sha", newTo),
			forwardMergePath("acme", "widgets", "main", approvedFrom, "NOT-LOWER-HEX"),
		} {
			badQuery := agentRequest(t, handler, http.MethodGet, target, nil, "agent-token")
			if code, _ := refusalOf(t, badQuery); badQuery.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Fatalf("bad query %s status=%d body=%s, want 400 INVALID_QUERY", target, badQuery.Code, badQuery.Body.String())
			}
		}
	})
}

func TestAForwardMergeWorkerHTTPErrorDoesNotExposeRepeatedCredentialsAtTheReadBoundary(t *testing.T) {
	t.Parallel()
	const token = "ghs_repeated_fixture_credential_must_not_be_returned"
	const diagnostic = "worker refused fetch"
	for _, tc := range []struct {
		echoes       int
		clippedBytes int
	}{
		{echoes: 2, clippedBytes: len(token) / 2},
		{echoes: 4, clippedBytes: len(token) - 1},
		{echoes: 8, clippedBytes: 3},
	} {
		t.Run(fmt.Sprintf("%d echoes and %d boundary bytes", tc.echoes, tc.clippedBytes), func(t *testing.T) {
			t.Parallel()
			base := strings.Repeat("a", 40)
			from := strings.Repeat("1", 40)
			to := strings.Repeat("2", 40)
			githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
				baseSHA: base, mintedToken: token,
			})
			prefix := diagnostic + ": " + strings.Repeat(token+" ", tc.echoes)
			// Earlier complete echoes shrink; the last echo is incomplete at the raw read bound.
			lastStart := 512 + len(token) - tc.clippedBytes
			body := prefix + strings.Repeat("x", lastStart-len(prefix)) + token
			var workerCalls atomic.Int32
			worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				workerCalls.Add(1)
				var req conflicts.ForwardMergeRequest
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Errorf("decode worker request: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if r.Method != http.MethodPost || r.URL.Path != "/v1/forward-merges" || req.FetchToken != token {
					t.Error("worker did not receive the forward-merge request's credential")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(http.StatusBadGateway)
				fmt.Fprint(w, body)
			}))
			testcleanup.Add(t, worker.Close)
			handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, worker.Client()), true)
			response := agentRequest(t, handler, http.MethodGet,
				forwardMergePath("acme", "widgets", "main", from, to), nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want a not-read response", response.Code, response.Body.String())
			}
			got := decodeStrict[forwardMergesResponse](t, response)
			if got.Read || got.ForwardMergeOnly || got.ConflictMerges != nil || got.Base != base || got.From != from || got.To != to {
				t.Fatalf("worker HTTP error answer = %+v, want read=false with the requested pair and resolved base", got)
			}
			_, tail, hasDiagnostic := strings.Cut(got.Reason, diagnostic)
			if !strings.Contains(got.Reason, "502") || !hasDiagnostic {
				t.Fatalf("worker error lost its failure status or safe diagnostic: %s", got.Reason)
			}
			if strings.Contains(got.Reason, token[:tc.clippedBytes]) || strings.Contains(response.Body.String(), token) {
				t.Fatal("forward-merge response exposed a credential fragment after repeated echoes shortened the worker error")
			}
			if len(diagnostic)+len(tail) > 512 {
				t.Fatalf("worker diagnostic has %d bytes, want at most 512", len(diagnostic)+len(tail))
			}
			if workerCalls.Load() != 1 {
				t.Fatalf("workerCalls = %d, want 1", workerCalls.Load())
			}
		})
	}
}

// A forward-merge read must not let the App's contents token or a redirected installation lookup
// reveal a repository the request viewer cannot read. Its hidden answer is the same not-read
// answer as an uninstalled repository, and neither GitHub nor the worker is asked.
func TestTheForwardMergeReadKeepsAHiddenRepositoryUnreadable(t *testing.T) {
	t.Parallel()
	const (
		base  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		from  = "1111111111111111111111111111111111111111"
		to    = "2222222222222222222222222222222222222222"
		token = "ghs_forward_merge_visibility"
	)
	app := &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}
	var githubCalls, workerCalls atomic.Int32
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{
		baseSHA: base, mintedToken: token, requests: &githubCalls,
	})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workerCalls.Add(1)
		var request conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("decode forward-merge request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: request.Pairs[0], ForwardMergeOnly: true, ConflictMerges: []string{},
		}}})
	}))
	testcleanup.Add(t, worker.Close)
	client := conflicts.NewClient(worker.URL, worker.Client())
	world := newActorSightWorldWith(t, rlsServerConfig{app: app, githubAPIBase: githubURL})
	world.served.deps.ConflictWorker = client
	if _, err := world.database.Pool.Exec(t.Context(), `update projects set default_repo = 'acme/widgets' where key = 'HUSH'`); err != nil {
		t.Fatal(err)
	}
	createdIssue(t, "file the repository's owning issue", world.as(t, rlsOwner, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": rlsHush, "title": "The repository's issue", "force": true,
	}))
	path := forwardMergePath("ACME", "Widgets", "main", from, to)
	before := world.asOK(t, rlsOwner, http.MethodGet, path, nil, http.StatusOK)
	if answer := decodeBody[forwardMergesResponse](t, before); !answer.Read || answer.Base != base || !answer.ForwardMergeOnly {
		t.Fatalf("the public repository's answer = %+v, want the worker's read verdict", answer)
	}
	if bob := world.asOK(t, rlsMember, http.MethodGet, path, nil, http.StatusOK); bob.Body.String() != before.Body.String() {
		t.Fatalf("all-public forward-merge answers differ:\n%s\n%s", bob.Body.String(), before.Body.String())
	}
	world.hush(t)
	githubBefore, workerBefore := githubCalls.Load(), workerCalls.Load()
	hidden := world.asOK(t, rlsMember, http.MethodGet, path, nil, http.StatusOK)
	if githubCalls.Load() != githubBefore || workerCalls.Load() != workerBefore {
		t.Fatalf("a hidden repository sent work outside Dispatch: GitHub %d->%d, worker %d->%d",
			githubBefore, githubCalls.Load(), workerBefore, workerCalls.Load())
	}
	absentURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{missingInstallation: true})
	absent := newRLSServer(t, world.database, rlsServerConfig{app: app, githubAPIBase: absentURL})
	absent.served.deps.ConflictWorker = client
	notInstalled := absent.asOK(t, rlsOwner, http.MethodGet, path, nil, http.StatusOK)
	if answer := decodeBody[forwardMergesResponse](t, hidden); answer.Read || answer.Base != "" || answer.ConflictMerges != nil ||
		hidden.Body.String() != notInstalled.Body.String() {
		t.Fatalf("hidden answer %s differs from the not-installed answer %s", hidden.Body.String(), notInstalled.Body.String())
	}
	if owner := world.asOK(t, rlsOwner, http.MethodGet, path, nil, http.StatusOK); owner.Body.String() != before.Body.String() {
		t.Fatalf("the owner's forward-merge answer changed after privacy:\n%s\nwant\n%s", owner.Body.String(), before.Body.String())
	}

	// The repository rule admits an unowned name to this full member, but its installation
	// lookup must not follow a redirect into the hidden repository.
	var redirectedCalls atomic.Int32
	redirectURL := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/open/installation" {
			http.Redirect(w, r, "/repos/acme/widgets/installation", http.StatusMovedPermanently)
			return
		}
		redirectedCalls.Add(1)
		w.WriteHeader(http.StatusNotFound)
	}})
	redirected := newRLSServer(t, world.database, rlsServerConfig{app: app, githubAPIBase: redirectURL})
	redirected.served.deps.ConflictWorker = client
	workerBefore = workerCalls.Load()
	response := redirected.asOK(t, rlsMember, http.MethodGet, forwardMergePath("acme", "open", "main", from, to), nil, http.StatusOK)
	if answer := decodeBody[forwardMergesResponse](t, response); answer.Read || answer.Base != "" ||
		redirectedCalls.Load() != 0 || workerCalls.Load() != workerBefore {
		t.Fatalf("a repository redirect reached its hidden target: answer=%+v redirected=%d worker=%d->%d",
			answer, redirectedCalls.Load(), workerBefore, workerCalls.Load())
	}
}
