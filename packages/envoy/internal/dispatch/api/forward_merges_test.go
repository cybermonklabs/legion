package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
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
}

func forwardMergeGitHub(t *testing.T, opts forwardMergeGitHubOptions) (string, *atomic.Int32, *atomic.Int32) {
	t.Helper()
	var branchReads atomic.Int32
	var pullsReads atomic.Int32
	upstream := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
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
		opts.app = &auth.AppConfig{ClientID: "Iv1.test", PEM: fixtureAppPEM(t)}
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
			if !commitid.Valid(req.Base) {
				http.Error(w, "base is not a whole commit id", http.StatusBadRequest)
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

func TestTheForwardMergeReadSaysWhetherEachNewCommitMergesTheBase(t *testing.T) {
	t.Parallel()
	o := mergewindowtest.NewOrigin(t)
	work := o.Clone(t)
	s5 := func(line string) string { return "s1\ns2\ns3\ns4\n" + line + "\ns6\ns7\ns8\ns9\n" }
	base := o.Commit(t, work, o.SHA("main"), "the base edits s5", map[string]string{"s.txt": s5("s5 base")})
	mergeBase := func(from string, clean bool, files map[string]string) string {
		o.Git(t, work, "checkout", "--quiet", "--detach", from)
		if clean {
			o.Git(t, work, "merge", "--quiet", "--no-ff", "--no-edit", base)
		}
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		o.Git(t, work, "add", "-A")
		sha := o.Git(t, work, "commit-tree", "-m", "merge the base", "-p", from, "-p", base, o.Git(t, work, "write-tree"))
		o.Push(t, work, sha)
		o.Git(t, work, "checkout", "--quiet", "--detach", sha)
		return sha
	}
	clean := mergeBase(o.SHA("p14"), true, nil)
	resolved := mergeBase(o.SHA("p11"), false, map[string]string{"s.txt": s5("s5 base and priority")})
	edited := mergeBase(o.SHA("p14"), true, map[string]string{"edit.txt": "an edit the merge adds\n"})
	ordinary := o.Commit(t, work, o.SHA("p14"), "an ordinary commit", map[string]string{"own.txt": "own\n"})

	realServer := httptest.NewServer(conflicts.NewHandler(t.TempDir(), o.URL(), 2))
	testcleanup.Add(t, realServer.Close)
	realWorker := conflicts.NewClient(realServer.URL, realServer.Client())
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			http.Error(w, "invalid worker request", http.StatusBadRequest)
			return
		}
		req.Repo = mergewindowtest.Repo
		answer, err := realWorker.ForwardMerges(r.Context(), req)
		if err != nil {
			t.Error(err)
			http.Error(w, "forward-merge read failed", http.StatusBadGateway)
			return
		}
		if err := json.NewEncoder(w).Encode(answer); err != nil {
			t.Error(err)
		}
	}))
	testcleanup.Add(t, worker.Close)
	githubURL, _, _ := forwardMergeGitHub(t, forwardMergeGitHubOptions{baseSHA: base, mintedToken: "ghs_forward_merge_contents_token"})
	handler := forwardMergeTestServer(t, githubURL, conflicts.NewClient(worker.URL, worker.Client()), true)
	for _, row := range []struct {
		name, from, to string
		baseOnly, only bool
		conflicts      []string
	}{
		{"a clean merge of the base", o.SHA("p14"), clean, true, true, []string{}},
		{"a merge of the base that resolves a conflict", o.SHA("p11"), resolved, true, false, []string{resolved}},
		{"a merge of the base that adds a file neither parent has", o.SHA("p14"), edited, true, false, []string{edited}},
		{"an ordinary commit", o.SHA("p14"), ordinary, false, false, []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := agentRequest(t, handler, http.MethodGet, forwardMergePath("acme", "widgets", "main", row.from, row.to), nil, "agent-token")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var got struct {
				Read             bool     `json:"read"`
				ForwardMergeOnly bool     `json:"forward_merge_only"`
				BaseMergesOnly   *bool    `json:"base_merges_only"`
				ConflictMerges   []string `json:"conflict_merges"`
				Reason           string   `json:"reason"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !got.Read || got.Reason != "" || got.BaseMergesOnly == nil || *got.BaseMergesOnly != row.baseOnly ||
				got.ForwardMergeOnly != row.only || got.ConflictMerges == nil || !slices.Equal(got.ConflictMerges, row.conflicts) {
				t.Fatalf("answer = %s, want read=true base_merges_only=%t forward_merge_only=%t conflict_merges=%v", response.Body.String(), row.baseOnly, row.only, row.conflicts)
			}
		})
	}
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

func TestForwardMergeReadsEnforceViewerRepositories(t *testing.T) {
	t.Parallel()
	const (
		base = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		from = "1111111111111111111111111111111111111111"
		to   = "2222222222222222222222222222222222222222"
	)
	var githubCalls, hiddenCalls, mints, workerCalls atomic.Int64
	upstream := githubtest.Server(t, githubtest.Spec{Record: func(r *http.Request) {
		githubCalls.Add(1)
		if strings.HasPrefix(r.URL.Path, "/repos/acme/hidden/") || r.URL.Path == "/repos/acme/hidden" {
			hiddenCalls.Add(1)
		}
		if r.Method == http.MethodPost {
			mints.Add(1)
		}
	}, Handle: func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/repos/acme/redirect/installation":
			http.Redirect(w, r, githubtest.URL(r, "/repos/acme/hidden/installation"), http.StatusMovedPermanently)
		case strings.HasSuffix(r.URL.Path, "/installation"):
			_, _ = w.Write([]byte(`{"id":101,"permissions":{"contents":"read"}}`))
		case strings.HasSuffix(r.URL.Path, "/access_tokens"):
			var input struct {
				RepositoryIDs []int64 `json:"repository_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
				t.Errorf("decode token request: %v", err)
			}
			w.WriteHeader(http.StatusCreated)
			if len(input.RepositoryIDs) == 0 {
				_, _ = w.Write([]byte(`{"token":"forward-reader","expires_at":"2099-01-01T00:00:00Z","permissions":{"contents":"read"}}`))
			} else {
				repository := "acme/owned"
				if input.RepositoryIDs[0] == 2 {
					repository = "acme/unowned"
				}
				_ = json.NewEncoder(w).Encode(map[string]any{
					"token": "forward-token", "expires_at": "2099-01-01T00:00:00Z", "permissions": map[string]string{"contents": "read"},
					"repository_selection": "selected", "repositories": []map[string]any{{"id": input.RepositoryIDs[0], "full_name": repository}},
				})
			}
		case strings.HasSuffix(r.URL.Path, "/git/ref/heads/main"):
			_, _ = w.Write([]byte(`{"ref":"refs/heads/main","object":{"sha":"` + base + `","type":"commit"}}`))
		case strings.HasPrefix(r.URL.Path, "/repos/"):
			repository := strings.TrimPrefix(r.URL.Path, "/repos/")
			id := 1
			if repository == "acme/unowned" {
				id = 2
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"id": id, "full_name": repository})
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	worker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		workerCalls.Add(1)
		var input conflicts.ForwardMergeRequest
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil || len(input.Pairs) != 1 {
			t.Errorf("worker request: %+v, %v", input, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{{
			Pair: input.Pairs[0], ForwardMergeOnly: true, ConflictMerges: []string{},
		}}})
	}))
	t.Cleanup(worker.Close)
	handler, database, _ := newTestServer(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.forward-owner", PEM: fixtureAppPEM(t)},
		githubAPIBase: upstream, conflictWorker: conflicts.NewClient(worker.URL, worker.Client()),
	})
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('limited', 'restricted');
		insert into projects (key, name, default_assignee) values ('OWN', 'Own', 'alice'), ('HIDDEN', 'Hidden', 'alice');
		insert into project_access (project_key, principal_kind, principal, added_by)
			values ('OWN', 'person', 'limited', '{"kind":"user","id":"alice"}');
		insert into repo_projects (repo, project, created_by) values
			('acme/owned', 'OWN', '{"kind":"user","id":"alice"}'),
			('acme/hidden', 'HIDDEN', '{"kind":"user","id":"alice"}');
	`); err != nil {
		t.Fatal(err)
	}
	if err := database.PrepareRepositoryPrivacy(t.Context(), "HIDDEN"); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'private' where key = 'HIDDEN'`); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		person, repository string
		status             int
	}{
		{"bob", "owned", http.StatusOK},
		{"limited", "owned", http.StatusOK},
		{"bob", "unowned", http.StatusOK},
		{"bob", "hidden", http.StatusNotFound},
		{"limited", "hidden", http.StatusNotFound},
		{"limited", "unowned", http.StatusNotFound},
	} {
		beforeGitHub, beforeMints, beforeWorker := githubCalls.Load(), mints.Load(), workerCalls.Load()
		response := dispatchRequest(t, handler, http.MethodGet, forwardMergePath("acme", row.repository, "main", from, to), nil, row.person)
		if response.Code != row.status {
			t.Fatalf("%s reading %s: %d %s, want %d", row.person, row.repository, response.Code, response.Body.String(), row.status)
		}
		if row.status == http.StatusNotFound {
			if githubCalls.Load() != beforeGitHub || mints.Load() != beforeMints || workerCalls.Load() != beforeWorker {
				t.Fatalf("%s reading %s sent a refused request upstream: GitHub +%d, mints +%d, worker +%d",
					row.person, row.repository, githubCalls.Load()-beforeGitHub, mints.Load()-beforeMints, workerCalls.Load()-beforeWorker)
			}
		} else if !decodeBody[forwardMergesResponse](t, response).Read || workerCalls.Load() != beforeWorker+1 {
			t.Fatalf("%s reading %s did not reach the worker and receive its verdict: %s", row.person, row.repository, response.Body.String())
		}
	}
	beforeHidden, beforeMints, beforeWorker := hiddenCalls.Load(), mints.Load(), workerCalls.Load()
	redirected := dispatchRequest(t, handler, http.MethodGet, forwardMergePath("acme", "redirect", "main", from, to), nil, "bob")
	if redirected.Code != http.StatusNotFound || strings.Contains(redirected.Body.String(), "hidden") {
		t.Fatalf("redirected forward-merge read: %d %s, want 404 naming no target", redirected.Code, redirected.Body.String())
	}
	if hiddenCalls.Load() != beforeHidden || mints.Load() != beforeMints || workerCalls.Load() != beforeWorker {
		t.Fatalf("redirected read reached the hidden repository, a mint or the worker: hidden +%d mints +%d worker +%d",
			hiddenCalls.Load()-beforeHidden, mints.Load()-beforeMints, workerCalls.Load()-beforeWorker)
	}
}
