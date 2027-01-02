//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const CarryIssue = "ACME-1"
const CarrySession = "ses-carry-tester"
const CarryReason = "merge of main only"

const carryBase = IntegrationCommit
const carryInstallationID = 35701

// MarkCarryBase marks the synthetic destination commit for the fixture's current pull observation.
func MarkCarryBase(t testing.TB, database *store.Store, repo string, number int, head string) {
	t.Helper()
	tag, err := database.Pool.Exec(t.Context(), `update pull_request_heads
		set base_sha = $4, base_sha_head = head_sha, base_sha_ref = base_ref, base_sha_event_at = event_at
		where repo = $1 and number = $2 and head_sha = $3 and base_ref <> '' and state in ('open', 'merged')`, repo, number, head, carryBase)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark the destination of %s#%d at %s: updated %d rows, error %v", repo, number, head, tag.RowsAffected(), err)
	}
}

// CarryRanges serves only the synthetic repositories and ranges declared by a fixture.
type CarryRanges struct {
	Worker             *conflicts.Client
	WorkerURL          string
	mu                 sync.RWMutex
	repos              map[int64]string
	ranges             map[carryRange]bool
	omitBaseMergesOnly bool
}

// OmitBaseMergesOnly answers as a conflict worker built before base_merges_only was added.
func (f *CarryRanges) OmitBaseMergesOnly() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.omitBaseMergesOnly = true
}

type carryRange struct {
	repo, from, to string
}

func NewCarryRanges(t testing.TB) *CarryRanges {
	t.Helper()
	f := &CarryRanges{repos: map[int64]string{}, ranges: map[carryRange]bool{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/forward-merges", f.forwardMerges)
	worker := httptest.NewServer(mux)
	testcleanup.Add(t, worker.Close)
	f.WorkerURL = worker.URL
	f.Worker = conflicts.NewClient(worker.URL, worker.Client())
	return f
}

func (f *CarryRanges) Allow(repo, from, to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.repos[TestRepositoryIDOf(repo)] = repo
	f.ranges[carryRange{repo, from, to}] = true
}

func (f *CarryRanges) Confirm(t testing.TB, database *store.Store, repo string, number int, from, to string) {
	t.Helper()
	MarkCarryBase(t, database, repo, number, to)
	f.Allow(repo, from, to)
}

func carryContentsToken(repositoryID int64) string {
	return "carry-fixture-contents-" + strconv.FormatInt(repositoryID, 10)
}

func (f *CarryRanges) forwardMerges(w http.ResponseWriter, r *http.Request) {
	var req conflicts.ForwardMergeRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || len(req.Pairs) != 2 {
		http.Error(w, "expected two forward-merge pairs", http.StatusBadRequest)
		return
	}
	carry, destination := req.Pairs[0], req.Pairs[1]
	f.mu.RLock()
	allowed := f.ranges[carryRange{req.Repo, carry.From, carry.To}]
	legacy := f.omitBaseMergesOnly
	f.mu.RUnlock()
	if !allowed || req.FetchToken != carryContentsToken(TestRepositoryIDOf(req.Repo)) ||
		req.Base != carryBase || destination != (conflicts.ForwardMergePair{From: carry.To, To: carryBase}) {
		http.Error(w, "the fixture does not confirm this range", http.StatusNotFound)
		return
	}
	if legacy {
		type answer struct {
			Pair             conflicts.ForwardMergePair `json:"pair"`
			ForwardMergeOnly bool                       `json:"forward_merge_only"`
			ConflictMerges   []string                   `json:"conflict_merges"`
		}
		_ = json.NewEncoder(w).Encode(map[string][]answer{"answers": {
			{Pair: carry, ForwardMergeOnly: true, ConflictMerges: []string{}},
			{Pair: destination, ConflictMerges: []string{}},
		}})
		return
	}
	_ = json.NewEncoder(w).Encode(conflicts.ForwardMergeResponse{Answers: []conflicts.ForwardMergeAnswer{
		{Pair: carry, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}},
		{Pair: destination, ConflictMerges: []string{}},
	}})
}

// GitHub provides the public repository and installation replies needed to mint a Contents token.
func (f *CarryRanges) GitHub(other http.HandlerFunc) http.HandlerFunc {
	mintPath := "/app/installations/" + strconv.Itoa(carryInstallationID) + "/access_tokens"
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == mintPath {
			f.mintContentsToken(w, r)
			return
		}
		if repoPath, found := strings.CutPrefix(r.URL.Path, "/repos/"); r.Method == http.MethodGet && found {
			if f.listsFormerHead(repoPath) {
				fmt.Fprint(w, `[]`)
				return
			}
			repo, installation := strings.CutSuffix(repoPath, "/installation")
			id := TestRepositoryIDOf(repo)
			f.mu.RLock()
			registered, known := f.repos[id]
			f.mu.RUnlock()
			allowed := known && registered == repo
			if allowed && installation {
				fmt.Fprintf(w, `{"id":%d,"app_slug":"dispatch-carry-fixture","permissions":{"contents":"read","pull_requests":"read"}}`, carryInstallationID)
				return
			}
			if allowed {
				fmt.Fprintf(w, `{"id":%d,"full_name":%q,"private":false,"visibility":"public","default_branch":"main"}`, id, repo)
				return
			}
		}
		other(w, r)
	}
}

func (f *CarryRanges) listsFormerHead(path string) bool {
	repo, commitPath, found := strings.Cut(path, "/commits/")
	sha, list := strings.CutSuffix(commitPath, "/pulls")
	if !found || !list {
		return false
	}
	f.mu.RLock()
	defer f.mu.RUnlock()
	for r := range f.ranges {
		if r.repo == repo && r.from == sha {
			return true
		}
	}
	return false
}

func (f *CarryRanges) mintContentsToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		RepositoryIDs []int64           `json:"repository_ids"`
		Permissions   map[string]string `json:"permissions"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid installation token request", http.StatusBadRequest)
		return
	}
	expires := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	if len(req.RepositoryIDs) == 0 && maps.Equal(req.Permissions, map[string]string{"contents": "read", "pull_requests": "read"}) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"carry-fixture-installation","expires_at":%q,"permissions":{"contents":"read","pull_requests":"read"}}`, expires)
		return
	}
	if len(req.RepositoryIDs) != 1 || !maps.Equal(req.Permissions, map[string]string{"contents": "read"}) {
		http.Error(w, "expected a repository-scoped Contents read token", http.StatusBadRequest)
		return
	}
	id := req.RepositoryIDs[0]
	f.mu.RLock()
	repo, allowed := f.repos[id]
	f.mu.RUnlock()
	if !allowed {
		http.Error(w, "unknown fixture repository", http.StatusNotFound)
		return
	}
	w.WriteHeader(http.StatusCreated)
	fmt.Fprintf(w, `{"token":%q,"expires_at":%q,"permissions":{"contents":"read","metadata":"read"},"repository_selection":"selected","repositories":[{"id":%d,"full_name":%q}]}`,
		carryContentsToken(id), expires, id, repo)
}
