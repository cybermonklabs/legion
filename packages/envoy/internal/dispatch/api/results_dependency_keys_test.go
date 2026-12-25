package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dependencyRow struct {
	name, route string
	applies     func(r *http.Request) bool
	key         func(r *http.Request) string
}

const (
	commitPullsRow   = "a commit's pull requests"
	pullRow          = "a pull request"
	pullCommitsRow   = "a pull request's commits"
	historyRow       = "a pull request's history"
	onBranchRow      = "a commit on a branch"
	holdsRow         = "a merge a commit holds"
	defaultBranchRow = "the repository's default branch"
	installationRow  = "the installation lookup"
	grantRow         = "the installation's grant"
	tokenRow         = "the installation's token"
)

const pageAttempts = 3

var dependencyKeys = []dependencyRow{
	{
		name: commitPullsRow, route: parityPulls,
		key: func(r *http.Request) string { return pullsKey(standInRepo(r), r.PathValue("sha")) },
	},
	{
		name: pullRow, route: parityPull,
		key: func(r *http.Request) string { return pullKey(standInRepo(r), r.PathValue("number")) },
	},
	{
		name: pullCommitsRow, route: parityPullCommits,
		key: func(r *http.Request) string {
			number, _ := strconv.Atoi(r.PathValue("number"))
			return messagesKey(standInRepo(r), number)
		},
	},
	{
		name: historyRow, route: parityCompare,
		applies: func(r *http.Request) bool { return r.URL.Query().Get("per_page") == "250" },
		key: func(r *http.Request) string {
			base, head := compareSides(r)
			return historyKeyOf(standInRepo(r), base, head)
		},
	},
	{
		name: onBranchRow, route: parityCompare,
		applies: func(r *http.Request) bool { base, _ := compareSides(r); return !commitid.Valid(base) },
		key: func(r *http.Request) string {
			base, head := compareSides(r)
			return onBranchKey(standInRepo(r), base, head)
		},
	},
	{
		name: holdsRow, route: parityCompare,
		applies: func(r *http.Request) bool {
			base, _ := compareSides(r)
			return commitid.Valid(base) && r.URL.Query().Get("per_page") == "1"
		},
		key: func(r *http.Request) string {
			commit, merge := compareSides(r)
			return holdsKey(standInRepo(r), commit, merge)
		},
	},
	{
		name: defaultBranchRow, route: parityRepository,
		key: func(r *http.Request) string { return repositoryKey(standInRepo(r)) },
	},
	{
		name: installationRow, route: parityInstallation,
		key: func(r *http.Request) string { return installationKey(standInRepo(r)) },
	},
	{
		name: grantRow, route: "GET /app/installations/{id}",
		key: func(r *http.Request) string { return grantKey(r.PathValue("id")) },
	},
	{
		name: tokenRow, route: parityToken,
		key: func(r *http.Request) string { return tokenKey(r.PathValue("id")) },
	},
}

func pullKey(repo, number string) string {
	return "pull request " + repo + "#" + number
}

func onBranchKey(repo, branch, sha string) string {
	return fmt.Sprintf("whether %s carries %s on %s", repo, sha, branch)
}

func holdsKey(repo, commit, merge string) string {
	return fmt.Sprintf("whether %s's %s holds %s", repo, commit, merge)
}

func historyKeyOf(repo, base, head string) string {
	return fmt.Sprintf("the history of %s from %s to %s", repo, base, head)
}

func repositoryKey(repo string) string {
	return "the repository " + repo
}

func installationKey(repo string) string {
	return "the installation of " + repo
}

func grantKey(installation string) string {
	return "the grant of installation " + installation
}

func tokenKey(installation string) string {
	return "a token of installation " + installation
}

func standInRepo(r *http.Request) string {
	return r.PathValue("owner") + "/" + r.PathValue("repo")
}

func compareSides(r *http.Request) (string, string) {
	base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
	return base, head
}

func rowOf(route string, r *http.Request) (string, string) {
	for _, row := range dependencyKeys {
		if row.route == route && (row.applies == nil || row.applies(r)) {
			return row.name, row.key(r)
		}
	}
	return "", route + " " + r.URL.Path
}

// TestEveryGitHubRouteOfTheResultsReadHasAKeyRow counts the fixed-commit comparisons and
// their authorization requests. Even when the tokens lapse, the grant serves both mints.
func TestEveryGitHubRouteOfTheResultsReadHasAKeyRow(t *testing.T) {
	t.Parallel()
	fixture := newKeyedFixture(t, true)
	fixture.leaveComparisonsMissing(t, true)
	fixture.coldGrant(t)
	read, requests := fixture.origin.read(t, fixture, discoveryWriter, "a read missing two fixed comparisons")
	wantKeyedSends(t, requests,
		standInRequest{row: grantRow, route: "GET /app/installations/{id}", key: grantKey("77"), status: http.StatusOK},
		keyedTokenSend(),
		keyedTokenSend(),
		keyedCompareSend(keyedOnMain, http.StatusOK),
		keyedCompareSend(keyedOffMain, http.StatusOK),
	)
	fixture.origin.wantComparisonCharges(t, 5, 5)
	wantKeyedCommitStands(t, read, "d1", keyedOnMain, model.CommitAtBasis, "")
	wantKeyedCommitStands(t, read, "m1", keyedOnMain, model.CommitAtBasis, "")
	wantKeyedCommitStands(t, read, "d1", keyedOffMain, model.CommitOtherCommit, "")
	wantKeyedStoredHold(t, fixture.origin.rig.database, keyedOnMain, delivery.Holds, true)
	wantKeyedStoredHold(t, fixture.origin.rig.database, keyedOffMain, delivery.DoesNotHold, true)
	requireNoCIReadOfGitHub(t, fixture.github.counter, "the read missing two fixed comparisons")
}

// TestOneResultsReadAsksGitHubEachKeyOnce reads non-comparison facts from the store.
// A missing fixed comparison gets one attempt even when two checks need it; a failed
// attempt can be retried by the next read, and a stored answer needs no request.
func TestOneResultsReadAsksGitHubEachKeyOnce(t *testing.T) {
	t.Parallel()
	for _, caller := range discoveryCallers {
		t.Run("one read by "+caller.who, func(t *testing.T) {
			t.Parallel()
			fixture := newKeyedFixture(t, false)
			database := fixture.origin.rig.database
			process := fixture.process(t, database)
			_, requests := process.read(t, fixture, caller, "the read without a fixed comparison to ask")
			ledger := ledgerOf(requests)
			for _, row := range dependencyKeys {
				t.Run(row.name, func(t *testing.T) {
					for _, key := range keyedReadKeys[row.name] {
						wantNoKeyedFetch(t, ledger, keyedKey{row: row.name, key: key})
					}
				})
			}
			wantKeyedSends(t, requests)
			process.wantComparisonCharges(t, 0, 0)

			fixture.leaveComparisonsMissing(t, false)
			fixture.github.mu.Lock()
			fixture.github.faults[holdsKey(parityRepo, keyedOnMain, keyedMerge)] = []int{http.StatusBadGateway}
			fixture.github.mu.Unlock()
			failed, requests := process.read(t, fixture, caller, "the read whose fixed comparison gets a 502")
			wantKeyedSends(t, requests, keyedInstallationSend(), keyedTokenSend(), keyedCompareSend(keyedOnMain, http.StatusBadGateway))
			process.wantComparisonCharges(t, 3, 3)
			for _, block := range []string{"d1", "m1"} {
				wantKeyedCommitStands(t, failed, block, keyedOnMain, model.CommitUnknown, model.ReasonReadFailed)
			}
			wantKeyedStoredHold(t, database, keyedOnMain, delivery.HoldUnknown, false)

			retried, requests := process.read(t, fixture, caller, "the next read retries the fixed comparison")
			wantKeyedSends(t, requests, keyedCompareSend(keyedOnMain, http.StatusOK))
			process.wantComparisonCharges(t, 4, 4)
			for _, block := range []string{"d1", "m1"} {
				wantKeyedCommitStands(t, retried, block, keyedOnMain, model.CommitAtBasis, "")
			}
			wantKeyedStoredHold(t, database, keyedOnMain, delivery.Holds, true)
			requireNoCIReadOfGitHub(t, fixture.github.counter, "the reads by "+caller.who)
		})
	}
	for _, fixture := range []struct {
		name        string
		pastTheList bool
		keys        []keyedKey
	}{
		{"a merge-time refresh and a discovery that name one pull request", false, []keyedKey{
			{row: pullRow, key: pullKey(parityRepo, "52")},
			{row: commitPullsRow, key: pullsKey(parityRepo, refreshedResultCommit)},
			{row: pullCommitsRow, key: messagesKey(parityRepo, 52)},
		}},
		{"a merge-time refresh and a discovery that name one merged pull request past the 250 commits GitHub lists", true, []keyedKey{
			{row: pullRow, key: pullKey(parityRepo, "52")},
			{row: commitPullsRow, key: pullsKey(parityRepo, refreshedResultCommit)},
			{row: pullCommitsRow, key: messagesKey(parityRepo, 52)},
			{row: historyRow, key: historyKeyOf(parityRepo, refreshedHistoryBase, refreshedPullHead)},
		}},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			t.Parallel()
			for _, caller := range discoveryCallers {
				t.Run(caller.who, func(t *testing.T) {
					t.Parallel()
					refreshed := newRefreshedPullFixture(t, fixture.pastTheList)
					read, requests := refreshed.origin.read(t, refreshed, caller, "the read with a missing merge time and no recorded pull requests for the commit")
					ledger := ledgerOf(requests)
					for _, asked := range fixture.keys {
						wantNoKeyedFetch(t, ledger, asked)
					}
					wantKeyedSends(t, requests)
					wantKeyedCommitStands(t, read, "k1", refreshedResultCommit, model.CommitUnknown, model.ReasonNotRecorded)
					pool := refreshed.origin.rig.database.Pool
					pull, found, err := delivery.MergedPullRequestOf(t.Context(), pool, parityRepo, 52, delivery.HeadAnswers{})
					if err != nil || !found || pull.HeadSHA != refreshedPullHead || pull.MergedAt != nil {
						t.Fatalf("the read must leave pull request 52's stored head and missing merge time as they were: %+v, found=%t, err=%v", pull, found, err)
					}
				})
			}
		})
	}
	t.Run("a key a stored fact answers", func(t *testing.T) {
		t.Parallel()
		fixture := newKeyedFixture(t, false)
		database := fixture.origin.rig.database
		fixture.leaveComparisonsMissing(t, false)
		writer := fixture.process(t, database)
		read, requests := writer.read(t, fixture, discoveryWriter, "the writer's read of a missing fixed comparison")
		wantKeyedSends(t, requests, keyedInstallationSend(), keyedTokenSend(), keyedCompareSend(keyedOnMain, http.StatusOK))
		writer.wantComparisonCharges(t, 3, 3)
		wantKeyedCommitStands(t, read, "m1", keyedOnMain, model.CommitAtBasis, "")
		wantKeyedStoredHold(t, database, keyedOnMain, delivery.Holds, true)

		reader := fixture.process(t, database)
		read, requests = reader.read(t, fixture, discoveryReadOnly, "a read-only read in a fresh process after the comparison was stored")
		ledger := ledgerOf(requests)
		for _, stored := range keyedStored {
			for counted, count := range ledger {
				if counted.key == stored {
					t.Errorf("the read asked GitHub for %s, which a stored fact answers, %d times, want none", stored, count)
				}
			}
		}
		wantKeyedSends(t, requests)
		reader.wantComparisonCharges(t, 0, 3)
		for _, block := range []string{"d1", "m1"} {
			wantKeyedCommitStands(t, read, block, keyedOnMain, model.CommitAtBasis, "")
		}
	})
}

func wantNoKeyedFetch(t *testing.T, ledger map[keyedKey]int, key keyedKey) {
	t.Helper()
	if count := ledger[key]; count != 0 {
		t.Errorf("the results read sent GitHub %d requests for %s, want zero", count, key.key)
	}
}

func wantKeyedSends(t *testing.T, got []standInRequest, want ...standInRequest) {
	t.Helper()
	count := func(requests []standInRequest) map[standInRequest]int {
		counts := make(map[standInRequest]int, len(requests))
		for _, request := range requests {
			counts[request]++
		}
		return counts
	}
	if !maps.Equal(count(got), count(want)) {
		t.Errorf("the results read sent GitHub %+v, want exactly %+v", got, want)
	}
}

func keyedInstallationSend() standInRequest {
	return standInRequest{row: installationRow, route: parityInstallation, key: installationKey(parityRepo), status: http.StatusOK}
}

func keyedTokenSend() standInRequest {
	return standInRequest{row: tokenRow, route: parityToken, key: tokenKey("77"), status: http.StatusCreated}
}

func keyedCompareSend(commit string, status int) standInRequest {
	return standInRequest{row: holdsRow, route: parityCompare, key: holdsKey(parityRepo, commit, keyedMerge),
		query: "per_page=1&page=2", status: status}
}

func wantKeyedCommitStands(t *testing.T, read issueResults, block, commit, answer, reason string) {
	t.Helper()
	for _, result := range checkOf(t, read, block).Results {
		if result.CommitSHA == commit {
			if stands := result.CommitStands; stands == nil || stands.Answer != answer || stands.Reason != reason {
				t.Errorf("%s's result at %s stands %+v, want %s (reason %q)", block, commit, stands, answer, reason)
			}
			return
		}
	}
	t.Errorf("the read holds no result for %s at %s", block, commit)
}

func wantKeyedStoredHold(t *testing.T, database *store.Store, commit string, answer delivery.HoldAnswer, found bool) {
	t.Helper()
	got, held, err := delivery.StoredCommitHolds(t.Context(), database.Pool, parityRepo, commit, keyedMerge)
	if err != nil || got != answer || held != found {
		t.Fatalf("the stored comparison of %s with %s returned %v, found=%t, err=%v; want %v, found=%t",
			commit, keyedMerge, got, held, err, answer, found)
	}
}

func (p keyedProcess) wantComparisonCharges(t *testing.T, calls, spent int) {
	t.Helper()
	if got := p.calls.resultsOf("77"); got != calls {
		t.Errorf("the process counted %d calls for installation 77 or the App under results, want %d: %s", got, calls, p.calls.text())
	}
	var got int
	if err := p.rig.database.Pool.QueryRow(t.Context(), `
		select coalesce((select cardinality(sends) from github_send_allowances where name = $1), 0)
	`, delivery.ResultsComparisonAllowance).Scan(&got); err != nil {
		t.Fatalf("read the comparison allowance: %v", err)
	}
	if got != spent {
		t.Errorf("the comparison allowance counted %d sends, want %d", got, spent)
	}
}

type keyedKey struct {
	row, key string
}

func (k keyedKey) compare(other keyedKey) int {
	return strings.Compare(k.row+"\x00"+k.key, other.row+"\x00"+other.key)
}

func ledgerOf(requests []standInRequest) map[keyedKey]int {
	ledger := make(map[keyedKey]int, len(requests))
	for _, request := range requests {
		ledger[keyedKey{row: request.row, key: request.key}]++
	}
	return ledger
}

type keyedGitHub struct {
	counter   *githubtest.Counter
	mu        sync.Mutex
	pulls     map[string]string
	merged    map[string]linkedMerge
	histories map[string]keyedHistory
	carries   map[string]bool
	faults    map[string][]int
	lapsing   bool
	refusals  int
	served    []standInRequest
}

type standInRequest struct {
	row, route, key, query string
	status                 int
}

type keyedHistory struct {
	number  int
	base    string
	commits []string
	merge   *linkedMerge
}

func keyedCommitsJSON(shas []string) []any {
	commits := make([]any, len(shas))
	for i, sha := range shas {
		commits[i] = map[string]any{"sha": sha, "commit": map[string]any{"message": "a step of the work"}}
	}
	return commits
}

func writeJSON(w http.ResponseWriter, body any) {
	encoded, err := json.Marshal(body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(encoded)
}

func newKeyedGitHub(t *testing.T, lapsing bool) *keyedGitHub {
	t.Helper()
	g := &keyedGitHub{
		pulls: map[string]string{}, merged: map[string]linkedMerge{}, histories: map[string]keyedHistory{}, carries: map[string]bool{},
		faults: map[string][]int{}, lapsing: lapsing,
	}
	mux, heads := http.NewServeMux(), &pullHeads{}
	g.route(mux, parityInstallation, func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"app_slug":"dispatch-test","permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	g.route(mux, "GET /app/installations/{id}", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"id":77,"permissions":{"contents":"read","pull_requests":"read"}}`)
	})
	g.route(mux, parityToken, func(w http.ResponseWriter, _ *http.Request) {
		g.mu.Lock()
		refused, expires := g.refusals > 0, time.Now().Add(pastTheRun)
		if refused {
			g.refusals--
		}
		if g.lapsing {
			expires = time.Now().Add(time.Minute)
		}
		g.mu.Unlock()
		if refused {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprint(w, `{"message":"Server Error"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_keyed_77","expires_at":%q}`, expires.Format(time.RFC3339))
	})
	g.route(mux, parityRepository, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, standInRepo(r))
	})
	g.route(mux, parityCommit, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"sha":%q}`, r.PathValue("sha"))
	})
	g.route(mux, parityPulls, func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		named, held := g.pulls[pullsKey(standInRepo(r), r.PathValue("sha"))]
		g.mu.Unlock()
		if !held {
			named = `[]`
		}
		fmt.Fprint(w, named)
	})
	g.route(mux, parityPull, func(w http.ResponseWriter, r *http.Request) {
		key := pullKey(standInRepo(r), r.PathValue("number"))
		g.mu.Lock()
		merge, held := g.merged[key]
		history, long := g.histories[key]
		g.mu.Unlock()
		switch {
		case long:
			pull := map[string]any{
				"number": history.number, "title": "Tidy the build", "body": "",
				"html_url": fmt.Sprintf("https://github.com/%s/pull/%d", parityRepo, history.number),
				"state":    "open", "merged": false, "updated_at": "2026-11-05T07:15:08Z", "commits": len(history.commits),
				"head": map[string]any{"ref": "legion/x", "sha": history.commits[len(history.commits)-1], "repo": map[string]any{"full_name": parityRepo}},
				"base": map[string]any{"ref": "main", "sha": history.base, "repo": map[string]any{"full_name": parityRepo}},
			}
			if merged := history.merge; merged != nil {
				pull["title"], pull["state"], pull["merged"], pull["updated_at"] = merged.title, "closed", true, linkedReadUpdatedAt
				pull["merged_at"], pull["merge_commit_sha"] = merged.mergedAt, merged.mergeCommit
				pull["head"] = map[string]any{"ref": merged.headRef, "sha": merged.headSHA, "repo": map[string]any{"full_name": parityRepo}}
			}
			writeJSON(w, pull)
		case held:
			merge.serve(w, standInRepo(r), r.PathValue("number"))
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	})
	g.route(mux, parityPullCommits, func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		history, long := g.histories[pullKey(standInRepo(r), r.PathValue("number"))]
		g.mu.Unlock()
		if !long {
			heads.serveCommitList(w, r)
			return
		}
		listed := history.commits[len(history.commits)-250:]
		page := requestedPage(r)
		from, to := min((page-1)*100, len(listed)), min(page*100, len(listed))
		if to < len(listed) {
			githubtest.LinkNextPage(w, r, page+1)
		}
		writeJSON(w, keyedCommitsJSON(listed[from:to]))
	})
	g.route(mux, parityCompare, func(w http.ResponseWriter, r *http.Request) {
		row, key := rowOf(parityCompare, r)
		if row == historyRow {
			base, head := compareSides(r)
			g.mu.Lock()
			var history keyedHistory
			for _, held := range g.histories {
				if held.base == base && held.commits[len(held.commits)-1] == head {
					history = held
				}
			}
			g.mu.Unlock()
			page := requestedPage(r)
			from, to := min((page-1)*250, len(history.commits)), min(page*250, len(history.commits))
			if to < len(history.commits) {
				githubtest.LinkNextPage(w, r, page+1)
			}
			writeJSON(w, map[string]any{"status": "ahead", "total_commits": len(history.commits), "commits": keyedCommitsJSON(history.commits[from:to])})
			return
		}
		g.mu.Lock()
		behind := g.carries[key]
		g.mu.Unlock()
		status := "diverged"
		if behind {
			status = "behind"
		}
		fmt.Fprintf(w, `{"status":%q}`, status)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		g.keep(standInRequest{route: route, key: route, query: r.URL.RawQuery, status: http.StatusNotFound})
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: heads.recording(mux).ServeHTTP})
	return g
}

func (g *keyedGitHub) route(mux *http.ServeMux, pattern string, serve http.HandlerFunc) {
	mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		row, key := rowOf(pattern, r)
		answer := &statusKept{ResponseWriter: w}
		g.mu.Lock()
		faults := g.faults[key]
		if len(faults) > 0 {
			g.faults[key] = faults[1:]
		}
		g.mu.Unlock()
		if len(faults) > 0 {
			answer.WriteHeader(faults[0])
			fmt.Fprintf(answer, `{"message":%q}`, http.StatusText(faults[0]))
		} else {
			serve(answer, r)
		}
		g.keep(standInRequest{row: row, route: pattern, key: key, query: r.URL.RawQuery, status: answer.served()})
	})
}

func (g *keyedGitHub) keep(request standInRequest) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.served = append(g.served, request)
}

func (g *keyedGitHub) mark() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.served)
}

func (g *keyedGitHub) since(mark int) []standInRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served[mark:])
}

func requestedPage(r *http.Request) int {
	if page, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil {
		return page
	}
	return 1
}

type statusKept struct {
	http.ResponseWriter
	status int
}

func (a *statusKept) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *statusKept) Write(body []byte) (int, error) {
	if a.status == 0 {
		a.status = http.StatusOK
	}
	return a.ResponseWriter.Write(body)
}

func (a *statusKept) served() int {
	if a.status == 0 {
		return http.StatusOK
	}
	return a.status
}

const (
	keyedHead        = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	keyedMergedHead  = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	keyedMerge       = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	keyedLinkedHead  = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	keyedUnheaded    = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	keyedBehind      = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	keyedHistoryBase = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	keyedOnMain      = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	keyedOffMain     = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
)

var keyedVerification = siblingChecks + "\n" + ciCheckBlock("c1", ciCheckKept) + "\n" +
	ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="go-vet"`) + "\n" +
	parityDefaultBranchCheck + "\n" + parityAfterMergeCheck

var keyedReadKeys = map[string][]string{
	commitPullsRow:   {pullsKey(parityRepo, keyedUnheaded), pullsKey(parityRepo, keyedBehind)},
	pullRow:          {pullKey(parityRepo, "51"), pullKey(parityRepo, "62")},
	pullCommitsRow:   {messagesKey(parityRepo, 62)},
	historyRow:       {historyKeyOf(parityRepo, keyedHistoryBase, keyedUnheaded)},
	onBranchRow:      {onBranchKey(parityRepo, "main", keyedOnMain), onBranchKey(parityRepo, "main", keyedOffMain)},
	holdsRow:         {holdsKey(parityRepo, keyedOnMain, keyedMerge)},
	defaultBranchRow: {repositoryKey(parityRepo)},
	installationRow:  {installationKey(parityRepo)},
	grantRow:         {grantKey("77")},
	tokenRow:         {tokenKey("77")},
}

var keyedStored = []string{
	pullsKey(parityRepo, keyedUnheaded),
	pullKey(parityRepo, "51"),
	onBranchKey(parityRepo, "main", keyedOnMain),
	onBranchKey(parityRepo, "main", keyedOffMain),
	holdsKey(parityRepo, keyedOnMain, keyedMerge),
}

type keyedFixture struct {
	identity *parityPair
	github   *keyedGitHub
	record   *ciRecordRig
	origin   keyedProcess
	issue    string
}

type keyedProcess struct {
	rig           *brokerTokenRig
	calls         *coldRateCalls
	documentClock *clocktest.Fake
}

func newKeyedFixture(t *testing.T, lapsing bool) *keyedFixture {
	t.Helper()
	fixture := &keyedFixture{identity: newParityIdentity(t, fixtureAppPEM(t)), github: newKeyedGitHub(t, lapsing), record: newCIRecordRig(t)}
	fixture.origin = fixture.process(t, nil)
	handler, database := fixture.origin.rig.handler, fixture.origin.rig.database
	fixture.issue = issueInRepository(t, handler, "KEYS", parityRepo, "Work whose results read GitHub").Key
	uploadDocument(t, handler, "/api/v1/issues/"+fixture.issue, "verification.md", keyedVerification)
	writeHead(t, database, parityRepo, 41, keyedHead, "open", fixture.issue)
	writeHeadOnBase(t, database, parityRepo, 51, keyedMergedHead, "merged", fixture.issue, "main")
	writeHead(t, database, parityLinkedRepo, 7, keyedLinkedHead, "open", "")
	linkPullRequests(t, handler, fixture.issue, "https://github.com/"+parityLinkedRepo+"/pull/7")
	for _, result := range []struct{ check, commit string }{
		{"k1", keyedBehind}, {"k1", keyedUnheaded}, {"k3", keyedUnheaded},
		{"d1", keyedOffMain}, {"d1", keyedOnMain}, {"m1", keyedOnMain}, {"k1", keyedHead},
	} {
		if response := recordResult(t, handler, fixture.issue, resultBody(result.check, "pass", result.commit, nil)); response.Code != http.StatusCreated {
			t.Fatalf("record %s's pass at %s: status=%d body=%s", result.check, result.commit, response.Code, response.Body.String())
		}
	}
	settleAndQuiesce(t, fixture.origin.rig, fixture.origin.documentClock)
	deliverCIRuns(t, fixture.record, parityRepo, keyedHead, []map[string]any{completedRun(1, ciCheckRun, "success")})
	github := fixture.github
	github.mu.Lock()
	defer github.mu.Unlock()
	pull62 := "[" + parityOpenPullTitled(62, keyedUnheaded, "Tidy the build") + "]"
	github.pulls[pullsKey(parityRepo, keyedUnheaded)] = pull62
	github.pulls[pullsKey(parityRepo, keyedBehind)] = pull62
	history := keyedHistory{number: 62, base: keyedHistoryBase}
	for i := range 298 {
		history.commits = append(history.commits, fmt.Sprintf("d0%038x", i))
	}
	history.commits = append(history.commits, keyedBehind, keyedUnheaded)
	github.histories[pullKey(parityRepo, "62")] = history
	github.merged[pullKey(parityRepo, "51")] = linkedMerge{
		title: fixture.issue + ": the work", headRef: "legion/work", headSHA: keyedMergedHead, base: "main",
		mergeCommit: keyedMerge, mergedAt: "2026-11-20T12:00:00Z",
	}
	github.carries[onBranchKey(parityRepo, "main", keyedOnMain)] = true
	github.carries[holdsKey(parityRepo, keyedOnMain, keyedMerge)] = true
	return fixture
}

func (f *keyedFixture) leaveComparisonsMissing(t *testing.T, two bool) {
	t.Helper()
	database := f.origin.rig.database
	now := time.Now()
	merge := time.Date(2026, time.November, 20, 12, 0, 0, 0, time.UTC)
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: parityRepo, Number: 51, HeadSHA: keyedMergedHead, HeadRef: "legion/work", BaseRef: "main",
		State: "merged", IssueKey: &f.issue, AttributionSource: "title", AttributionComplete: true,
		Title: f.issue + ": the work", URL: "https://github.com/" + parityRepo + "/pull/51",
		EventAt: &now, CheckedAt: &now, MergeCommitSHA: keyedMerge, MergedAt: &merge,
	}); err != nil {
		t.Fatalf("store the merge of pull request 51: %v", err)
	}
	writeResultsDefaultBranch(t, database, parityRepo, "main")
	carried, absent := []string{keyedOnMain}, []string{keyedOffMain}
	if two {
		carried, absent = append(carried, keyedOffMain), nil
	}
	writeResultsBranchMembership(t, database, parityRepo, "main", keyedOnMain, carried, absent)
	for _, commit := range carried {
		wantKeyedStoredHold(t, database, commit, delivery.HoldUnknown, false)
	}
}

const (
	refreshedPullHead     = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	refreshedPullMerge    = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	refreshedResultCommit = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
	refreshedHistoryBase  = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
)

func newRefreshedPullFixture(t *testing.T, pastTheList bool) *keyedFixture {
	t.Helper()
	fixture := &keyedFixture{identity: newParityIdentity(t, fixtureAppPEM(t)), github: newKeyedGitHub(t, false)}
	fixture.origin = fixture.process(t, nil)
	handler, database := fixture.origin.rig.handler, fixture.origin.rig.database
	fixture.issue = issueInRepository(t, handler, "KEYR", parityRepo, "Work whose merge a read refreshes").Key
	uploadDocument(t, handler, "/api/v1/issues/"+fixture.issue, "verification.md", parityBeforeMergeCheck)
	writeHeadOnBase(t, database, parityRepo, 51, keyedMergedHead, "merged", fixture.issue, "main")
	writeHeadOnBase(t, database, parityRepo, 52, refreshedPullHead, "merged", fixture.issue, "main")
	if _, err := database.Pool.Exec(t.Context(),
		`update pull_request_heads set merged_at = null, attribution_rule = 0 where repo = $1 and number = 52`, parityRepo); err != nil {
		t.Fatalf("store %s#52 with no time of merge, judged by an older rule: %v", parityRepo, err)
	}
	keyless, _, _ := newTestServer(t, testServerOptions{store: database})
	if response := recordResult(t, keyless, fixture.issue, resultBody("k1", "pass", refreshedResultCommit, nil)); response.Code != http.StatusCreated {
		t.Fatalf("record k1's pass at %s: status=%d body=%s", refreshedResultCommit, response.Code, response.Body.String())
	}
	settleAndQuiesce(t, fixture.origin.rig, fixture.origin.documentClock)
	github := fixture.github
	github.mu.Lock()
	defer github.mu.Unlock()
	merge := linkedMerge{
		title: "Tidy the build", headRef: "legion/tidy", headSHA: refreshedPullHead, base: "main",
		mergeCommit: refreshedPullMerge, mergedAt: "2026-11-20T12:00:00Z",
	}
	if pastTheList {
		history := keyedHistory{number: 52, base: refreshedHistoryBase, merge: &merge}
		history.commits = append(history.commits, refreshedResultCommit)
		for i := range 298 {
			history.commits = append(history.commits, fmt.Sprintf("e0%038x", i))
		}
		history.commits = append(history.commits, refreshedPullHead)
		github.histories[pullKey(parityRepo, "52")] = history
	} else {
		github.merged[pullKey(parityRepo, "52")] = merge
	}
	github.pulls[pullsKey(parityRepo, refreshedResultCommit)] = fmt.Sprintf(`[{"number":52,"title":%q,"body":"",
		"html_url":"https://github.com/%s/pull/52","state":"closed","merged_at":%q,"merge_commit_sha":%q,
		"updated_at":%q,"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`,
		merge.title, parityRepo, merge.mergedAt, merge.mergeCommit, linkedReadUpdatedAt, merge.headRef, merge.headSHA, parityRepo)
	return fixture
}

func (f *keyedFixture) process(t *testing.T, database *store.Store) keyedProcess {
	t.Helper()
	process := keyedProcess{documentClock: clocktest.New(time.Now()), calls: &coldRateCalls{}}
	rate := githubrate.NewCounter()
	rate.SetRecorder(process.calls.record)
	options := testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: f.identity.appKey},
		githubAPIBase: f.github.counter.URL(),
		documentClock: process.documentClock,
		githubRate:     rate,
		store:         database,
	}
	if database == nil {
		options.ciRecord = f.record
	}
	process.rig = newBrokerTokenRigOn(t, options)
	process.rig.served.resultsClock = f.identity.clock.now
	process.rig.broker.Says(parityWriterToken, f.identity.writing)
	process.rig.broker.Says(parityReadOnlyToken, f.identity.narrowed)
	return process
}

func (f *keyedFixture) coldGrant(t *testing.T) {
	t.Helper()
	owner, repo, _ := strings.Cut(parityRepo, "/")
	if _, err := f.origin.rig.deps.GitHub.RepositoryToken(t.Context(), owner, repo); err != nil {
		t.Fatalf("prime the installation lookup for %s: %v", parityRepo, err)
	}
	f.github.mu.Lock()
	f.github.refusals = 1
	f.github.mu.Unlock()
	if _, err := f.origin.rig.deps.GitHub.RepositoryToken(t.Context(), "acme", "elsewhere"); err == nil {
		t.Fatal("GitHub minted the token for acme/elsewhere it was to refuse")
	}
}

func (p keyedProcess) read(t *testing.T, f *keyedFixture, caller discoveryCaller, what string) (issueResults, []standInRequest) {
	t.Helper()
	settleAndQuiesce(t, p.rig, p.documentClock)
	mark := f.github.mark()
	received := len(f.github.counter.Requests())
	response := testwait.Receive(t, what, p.start(t, f, caller))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	awaitBackgroundWrites(t, p.rig.served)
	requests := f.github.since(mark)
	if sent := len(f.github.counter.Requests()) - received; sent != len(requests) {
		t.Fatalf("%s, by %s: the GitHub relay took %d requests, but the key recorder saw %d", what, caller.who, sent, len(requests))
	}
	ledger := ledgerOf(requests)
	for _, counted := range slices.SortedFunc(maps.Keys(ledger), keyedKey.compare) {
		t.Logf("%s, by %s: %s: %d requests", what, caller.who, counted.key, ledger[counted])
	}
	return decodeBody[issueResults](t, response), requests
}

func (p keyedProcess) start(t *testing.T, f *keyedFixture, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := f.identity.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/results", caller.token, nil)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response <- p.rig.serve(request)
	}()
	return response
}
