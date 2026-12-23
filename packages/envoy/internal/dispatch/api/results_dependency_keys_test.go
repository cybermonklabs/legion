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

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type dependencyRow struct {
	name, route     string
	pages, attempts int
	applies         func(r *http.Request) bool
	key             func(r *http.Request) string
}

const (
	commitPullsRow   = "a commit's pull requests"
	pullRow          = "a pull request"
	pullCommitsRow   = "a pull request's commits"
	historyRow       = "a pull request's history"
	onBranchRow      = "a commit on a branch"
	holdsRow         = "a merge a commit holds"
	defaultBranchRow = "the repository's default branch"
	checkRunsRow     = "a head's check runs"
	installationRow  = "the installation lookup"
	grantRow         = "the installation's grant"
	tokenRow         = "the installation's token"
)

// historyPages is the most pages of a comparison one history read fetches: delivery's
// maxHistoryCommits over its comparePageSize, at 250 commits a page.
const historyPages = 40

const pageAttempts = 3

var dependencyKeys = []dependencyRow{
	{
		name: commitPullsRow, route: parityPulls,
		pages: 1, attempts: pageAttempts,
		key: func(r *http.Request) string { return pullsKey(standInRepo(r), r.PathValue("sha")) },
	},
	{
		name: pullRow, route: parityPull,
		pages: 1, attempts: pageAttempts,
		key: func(r *http.Request) string { return pullKey(standInRepo(r), r.PathValue("number")) },
	},
	{
		name: pullCommitsRow, route: parityPullCommits,
		pages: 3, attempts: pageAttempts,
		key: func(r *http.Request) string {
			number, _ := strconv.Atoi(r.PathValue("number"))
			return messagesKey(standInRepo(r), number)
		},
	},
	// Keyed by the repository, the number and the head the caller holds the pull request at:
	// delivery.CommitMessageReads, whose history read compares the pull request's base and head,
	// 250 commits a page, up to historyPages pages.
	{
		name: historyRow, route: parityCompare,
		pages: historyPages, attempts: pageAttempts,
		applies: func(r *http.Request) bool { return r.URL.Query().Get("per_page") == "250" },
		key: func(r *http.Request) string {
			base, head := compareSides(r)
			return historyKeyOf(standInRepo(r), base, head)
		},
	},
	{
		name: onBranchRow, route: parityCompare,
		pages: 1, attempts: 1,
		applies: func(r *http.Request) bool { base, _ := compareSides(r); return !commitid.Valid(base) },
		key: func(r *http.Request) string {
			base, head := compareSides(r)
			return onBranchKey(standInRepo(r), base, head)
		},
	},
	{
		name: holdsRow, route: parityCompare,
		pages: 1, attempts: 1,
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
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return repositoryKey(standInRepo(r)) },
	},
	{
		name: checkRunsRow, route: parityCheckRuns,
		pages: ciCheckRunPages, attempts: 1,
		key: func(r *http.Request) string { return checkRunsKey(standInRepo(r), r.PathValue("sha")) },
	},
	{
		name: installationRow, route: parityInstallation,
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return installationKey(standInRepo(r)) },
	},
	{
		name: grantRow, route: "GET /app/installations/{id}",
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return grantKey(r.PathValue("id")) },
	},
	{
		name: tokenRow, route: parityToken,
		pages: 1, attempts: 1,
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

func checkRunsKey(repo, sha string) string {
	return "the check runs of " + repo + " at " + sha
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

// TestEveryGitHubRouteOfTheResultsReadHasAKeyRow reads the fixture newKeyedFixture builds as a
// writer. The installation's grant is asked only where the grant cache is cold while the
// repository's installation is still cached and its token has lapsed: the stand-in mints tokens
// that lapse at once, and the test lets the grant go cold by a mint GitHub refuses for another
// repository, which forgets that repository and the grant alone (githubapp.Client.token), before
// the read. That read asks the grant once, however many tokens it mints.
func TestEveryGitHubRouteOfTheResultsReadHasAKeyRow(t *testing.T) {
	t.Parallel()
	fixture := newKeyedFixture(t, true)
	fixture.coldGrant(t)
	_, requests := fixture.origin.read(t, fixture, discoveryWriter, "the full read")
	ledger := ledgerOf(requests)
	grant := ledger[keyedKey{row: grantRow, key: grantKey("77")}]
	tokens := ledger[keyedKey{row: tokenRow, key: tokenKey("77")}]
	if grant == nil || grant.fetches != 1 || grant.requests != 1 {
		t.Errorf("the read asked GitHub for %s in %v, want once", grantKey("77"), grant)
	}
	if tokens == nil || tokens.requests < 2 {
		t.Errorf("the read minted %v tokens of installation 77, want two or more, each needing the grant, since every token lapses at once", tokens)
	}
}

// TestOneResultsReadAsksGitHubEachKeyOnce reads the fixture newKeyedFixture builds, in which each
// key of the key table is asked from two places, on a Dispatch process of its own whose GitHub
// client and caches are cold, once by a writer and once by a read-only caller, each on a Dispatch
// of its own, and asserts for each row that the read fetched each key it asked once, each fetch
// inside its route's bounds, and each key the fixture asks from two places among them
// (keyedTwice). GitHub answers the first read of keyedUnheaded's pull requests 502, so its one
// fetch is two requests. Pull request 62, which both those commits name, is past the 250 commits
// GitHub lists, so the read fetches its commit list, its read and its comparison once each.
//
// A process that reads after a writer's read stored what it learned fetches no key a stored fact
// answers. A read whose merge-time refresh of a pull
// request (refreshMerge) and whose discovery of a result's commit both attribute that pull request
// from its commit messages pages its commits once, a writer's and a read-only caller's alike
// (newRefreshedPullFixture): the refresh reads them through the read's own memo
// (comparisonReader.messages).
//
// The controls are the reader's memos: without the commits memo (onBranch), a read-only read
// fetches whether main carries keyedOnMain twice, where a writer's second ask reads the
// branch_commits row its first stored; and without the speculative read the walk already holds
// (readThroughHead's reads), each read fetches the pull requests of keyedUnheaded and keyedBehind
// twice. The reader's askedPulls alone is no control here: within one issue's read its readThroughs
// memo, a writer's claim and the speculative read each hold the second fetch of the pair off.
func TestOneResultsReadAsksGitHubEachKeyOnce(t *testing.T) {
	t.Parallel()
	for _, caller := range discoveryCallers {
		t.Run("one read by "+caller.who, func(t *testing.T) {
			t.Parallel()
			fixture := newKeyedFixture(t, false)
			_, requests := fixture.process(t, fixture.origin.rig.database).read(t, fixture, caller, "the read")
			ledger := ledgerOf(requests)
			for _, row := range dependencyKeys {
				t.Run(row.name, func(t *testing.T) {
					wantOneFetchEach(t, ledger, row, keyedTwice[row.name])
				})
			}
			if counted := ledger[keyedKey{row: commitPullsRow, key: pullsKey(parityRepo, keyedUnheaded)}]; counted == nil || counted.requests != 2 {
				t.Errorf("the read asked GitHub for %s in %v, want one fetch of two requests: a 502 and its retry",
					pullsKey(parityRepo, keyedUnheaded), counted)
			}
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
		// The refresh and the history read each need the read of the pull request, which carries
		// the count of its commits, its base and its head: they ask it once between them.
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
					_, requests := refreshed.origin.read(t, refreshed, caller, "the read that refreshes pull request 52 and discovers it")
					ledger := ledgerOf(requests)
					for _, asked := range fixture.keys {
						if counted := ledger[asked]; counted == nil || counted.fetches != 1 || (asked.row == pullRow && counted.requests != 1) {
							t.Errorf("the read fetched %s %v, want one fetch, of one request for the pull request: the refresh and the discovery each need it", asked.key, counted)
						}
					}
				})
			}
		})
	}
	t.Run("a key a stored fact answers", func(t *testing.T) {
		t.Parallel()
		fixture := newKeyedFixture(t, false)
		database := fixture.origin.rig.database
		fixture.process(t, database).read(t, fixture, discoveryWriter, "the writer's read")
		_, requests := fixture.process(t, database).read(t, fixture, discoveryReadOnly, "a read-only read in a process of its own after it")
		ledger := ledgerOf(requests)
		for _, stored := range keyedStored {
			for counted, count := range ledger {
				if counted.key == stored {
					t.Errorf("the read asked GitHub for %s, which a stored fact answers, %d times (%+v), want none", stored, count.requests, count)
				}
			}
		}
	})
}

func wantOneFetchEach(t *testing.T, ledger map[keyedKey]*keyedCount, row dependencyRow, twice []string) {
	t.Helper()
	for _, counted := range slices.SortedFunc(maps.Keys(ledger), keyedKey.compare) {
		if counted.row != row.name {
			continue
		}
		count := ledger[counted]
		t.Logf("%s: %s", counted.key, count)
		if count.fetches != 1 {
			t.Errorf("the read fetched %s %d times (%s), want once", counted.key, count.fetches, count)
		}
		for _, past := range count.past {
			t.Errorf("a fetch of %s went past its route's bounds: %s", counted.key, past)
		}
	}
	for _, key := range twice {
		if ledger[keyedKey{row: row.name, key: key}] == nil {
			t.Errorf("the read asked GitHub nothing for %s, which the fixture asks from two places", key)
		}
	}
}

type keyedKey struct {
	row, key string
}

func (k keyedKey) compare(other keyedKey) int {
	return strings.Compare(k.row+"\x00"+k.key, other.row+"\x00"+other.key)
}

type keyedCount struct {
	fetches, requests int
	past              []string
	last              *standInRequest
	attempts          int
}

func (c *keyedCount) String() string {
	return fmt.Sprintf("%d fetches, %d requests", c.fetches, c.requests)
}

func ledgerOf(requests []standInRequest) map[keyedKey]*keyedCount {
	ledger := map[keyedKey]*keyedCount{}
	for index := range requests {
		request := &requests[index]
		key := keyedKey{row: request.row, key: request.key}
		count := ledger[key]
		if count == nil {
			count = &keyedCount{}
			ledger[key] = count
		}
		count.requests++
		pages, attempts := 1, 1
		if row := dependencyRowNamed(request.row); row != nil {
			pages, attempts = row.pages, row.attempts
		}
		switch last := count.last; {
		case last != nil && last.page == request.page && (last.status == http.StatusBadGateway || last.status == http.StatusGatewayTimeout):
			count.attempts++
			if count.attempts > attempts {
				count.past = append(count.past, fmt.Sprintf("try %d of page %d, past %d tries", count.attempts, request.page, attempts))
			}
		case last != nil && last.status == http.StatusOK && request.page == last.page+1:
			count.attempts = 1
			if request.page > pages {
				count.past = append(count.past, fmt.Sprintf("page %d, past %d pages", request.page, pages))
			}
		default:
			count.fetches++
			count.attempts = 1
		}
		count.last = request
	}
	return ledger
}

func dependencyRowNamed(name string) *dependencyRow {
	for index := range dependencyKeys {
		if dependencyKeys[index].name == name {
			return &dependencyKeys[index]
		}
	}
	return nil
}

type keyedGitHub struct {
	url    string
	mu     sync.Mutex
	pulls  map[string]string
	merged map[string]linkedMerge
	// histories is the open pull requests past the 250 commits GitHub lists, by pullKey: their
	// read, their commit list (the newest 250) and the compare of their base and head.
	histories map[string]keyedHistory
	carries   map[string]bool
	runs      map[string][]map[string]any
	faults    map[string][]int
	lapsing   bool
	refusals  int
	served    []standInRequest
}

type standInRequest struct {
	row, route, key string
	page, status    int
}

// keyedHistory is one pull request of parityRepo past the 250 commits GitHub lists, titled with no
// issue's key, from the branch legion/x into main: its base commit and its commits, oldest first,
// the last its head, none of whose messages names an issue. It is open, or merged as merge says
// where merge is set.
type keyedHistory struct {
	number  int
	base    string
	commits []string
	merge   *linkedMerge
}

// keyedCommitsJSON is the commits of shas as GitHub lists them, each with a message that names no
// issue.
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
		runs: map[string][]map[string]any{}, faults: map[string][]int{}, lapsing: lapsing,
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
	g.route(mux, parityCheckRuns, func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		runs := g.runs[checkRunsKey(standInRepo(r), r.PathValue("sha"))]
		g.mu.Unlock()
		if requestedPage(r) != 1 || runs == nil {
			runs = []map[string]any{}
		}
		body, err := json.Marshal(map[string]any{"total_count": len(runs), "check_runs": runs})
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = w.Write(body)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		g.keep(standInRequest{route: route, key: route, page: requestedPage(r), status: http.StatusNotFound})
		w.WriteHeader(http.StatusNotFound)
		fmt.Fprint(w, `{"message":"Not Found"}`)
	})
	g.url = githubtest.Server(t, githubtest.Spec{Handle: heads.recording(mux).ServeHTTP})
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
		g.keep(standInRequest{row: row, route: pattern, key: key, page: requestedPage(r), status: answer.served()})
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

var keyedTwice = map[string][]string{
	commitPullsRow:   {pullsKey(parityRepo, keyedUnheaded), pullsKey(parityRepo, keyedBehind)},
	pullRow:          {pullKey(parityRepo, "51"), pullKey(parityRepo, "62")},
	pullCommitsRow:   {messagesKey(parityRepo, 62)},
	historyRow:       {historyKeyOf(parityRepo, keyedHistoryBase, keyedUnheaded)},
	onBranchRow:      {onBranchKey(parityRepo, "main", keyedOnMain), onBranchKey(parityRepo, "main", keyedOffMain)},
	holdsRow:         {holdsKey(parityRepo, keyedOnMain, keyedMerge)},
	defaultBranchRow: {repositoryKey(parityRepo)},
	checkRunsRow:     {checkRunsKey(parityRepo, keyedHead), checkRunsKey(parityLinkedRepo, keyedLinkedHead)},
	installationRow:  {installationKey(parityRepo), installationKey(parityLinkedRepo)},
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
	origin   keyedProcess
	issue    string
}

type keyedProcess struct {
	rig           *brokerTokenRig
	documentClock *clocktest.Fake
}

func newKeyedFixture(t *testing.T, lapsing bool) *keyedFixture {
	t.Helper()
	fixture := &keyedFixture{identity: newParityIdentity(t, fixtureAppPEM(t)), github: newKeyedGitHub(t, lapsing)}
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
	github := fixture.github
	github.mu.Lock()
	defer github.mu.Unlock()
	pull62 := "[" + parityOpenPullTitled(62, keyedUnheaded, "Tidy the build") + "]"
	github.pulls[pullsKey(parityRepo, keyedUnheaded)] = pull62
	github.pulls[pullsKey(parityRepo, keyedBehind)] = pull62
	github.faults[pullsKey(parityRepo, keyedUnheaded)] = []int{http.StatusBadGateway}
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
	github.runs[checkRunsKey(parityRepo, keyedHead)] = []map[string]any{completedRun(1, ciCheckRun, "success")}
	return fixture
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
	if response := recordResult(t, handler, fixture.issue, resultBody("k1", "pass", refreshedResultCommit, nil)); response.Code != http.StatusCreated {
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
		for i := range 298 {
			history.commits = append(history.commits, fmt.Sprintf("e0%038x", i))
		}
		history.commits = append(history.commits, refreshedResultCommit, refreshedPullHead)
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
	process := keyedProcess{documentClock: clocktest.New(time.Now())}
	process.rig = newBrokerTokenRigOn(t, testServerOptions{
		app:           &auth.AppConfig{ClientID: "Iv1.test", PEM: f.identity.appKey},
		githubAPIBase: f.github.url,
		documentClock: process.documentClock,
		store:         database,
	})
	process.rig.served.resultsClock = f.identity.clock.now
	process.rig.broker.Says(parityWriterToken, f.identity.writing)
	process.rig.broker.Says(parityReadOnlyToken, f.identity.narrowed)
	return process
}

func (f *keyedFixture) coldGrant(t *testing.T) {
	t.Helper()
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
	response := testwait.Receive(t, what, p.start(t, f, caller))
	if response.Code != http.StatusOK {
		t.Fatalf("%s, by %s: status=%d body=%s", what, caller.who, response.Code, response.Body.String())
	}
	awaitBackgroundWrites(t, p.rig.served)
	requests := f.github.since(mark)
	ledger := ledgerOf(requests)
	for _, counted := range slices.SortedFunc(maps.Keys(ledger), keyedKey.compare) {
		t.Logf("%s, by %s: %s: %s", what, caller.who, counted.key, ledger[counted])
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
