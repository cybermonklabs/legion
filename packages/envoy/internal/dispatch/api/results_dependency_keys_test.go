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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// results_dependency_keys_test.go holds what one results read asks GitHub, by the key the code
// keys each read by (dependencyKeys): every route the read calls has a row of that table, and one
// read fetches each key at most once, so two places of one read that need one answer, two checks
// at one commit, two checks at one head, two repositories of one installation, share one fetch. A
// fetch is the first request for its key with its pages and the retries a fault caused, and its
// requests stay inside the page and retry bounds of its route. A key a stored fact answers is not
// fetched at all. Two reads at once are logged together, and no bound is asserted on them, since
// the stand-in cannot tell which read made a request.

// dependencyRow is one row of the key table: a GitHub route the results read calls, the key the
// code keys the read by (key, for a request the stand-in served, as the code keys it), and the
// bounds of one fetch of it: the most pages one fetch reads, and the most tries of one page, where
// a read retries a page GitHub timed out (githubPageAttempts in delivery/github_pages.go). applies
// picks, of two rows of one route, the one a request is of. The comment above each row names the
// place in the code that keys the read.
type dependencyRow struct {
	name, route     string
	pages, attempts int
	applies         func(r *http.Request) bool
	key             func(r *http.Request) string
}

// The names of the key table's rows (dependencyRow.name), which a test looks a row up by, so a
// renamed row fails to compile rather than leaving a lookup of it empty.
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

// pageAttempts is delivery's githubPageAttempts: how many times readGitHubPage asks for one page
// that GitHub answered with a timeout, a 502 or a 504.
const pageAttempts = 3

// dependencyKeys is the key table: every GitHub route the results read calls, keyed as the code
// keys it. A route the read calls that no row names fails
// TestEveryGitHubRouteOfTheResultsReadHasAKeyRow, and its row is added here, with the place that
// keys it.
var dependencyKeys = []dependencyRow{
	// Keyed by the repository and the commit: delivery.commitPullKey, and the reader's
	// askedPulls and speculative reads, each naming a linked repository by the one spelling the read
	// walks it by (comparisonReader.spellings). The reader's walk memo, readThroughs, adds the
	// result's issue to that pair, the repository named as the one the result's commit is of, ""
	// for the issue's own (readThroughKey).
	{
		name: commitPullsRow, route: parityPulls,
		pages: 1, attempts: pageAttempts,
		key: func(r *http.Request) string { return pullsKey(standInRepo(r), r.PathValue("sha")) },
	},
	// Keyed by the repository and the number: delivery.fetchPullRequestPayload through the read's
	// memo (delivery.CommitMessageReads.pullRequest), which a refresh and a history read of one
	// request share, and the read's mergeTimeFills (refreshMerge).
	{
		name: pullRow, route: parityPull,
		pages: 1, attempts: pageAttempts,
		key: func(r *http.Request) string { return pullKey(standInRepo(r), r.PathValue("number")) },
	},
	// Keyed by the repository, the number and the head the caller holds the pull request at:
	// delivery.CommitMessageReads. GitHub lists 250 commits at most, three pages of 100.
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
	// Keyed by the repository, the branch and the commit: the reader's commits memo (onBranch) and
	// branch_commits.
	{
		name: onBranchRow, route: parityCompare,
		pages: 1, attempts: 1,
		applies: func(r *http.Request) bool { base, _ := compareSides(r); return !isCommitSHA(base) },
		key: func(r *http.Request) string {
			base, head := compareSides(r)
			return onBranchKey(standInRepo(r), base, head)
		},
	},
	// Keyed by the repository, the commit and the merge: the reader's holdAnswers (holds) and
	// commit_holds. Its compare asks one commit a page (githubapp.Client.CommitOnBranch), which
	// tells it from a history read's compare of two commits.
	{
		name: holdsRow, route: parityCompare,
		pages: 1, attempts: 1,
		applies: func(r *http.Request) bool {
			base, _ := compareSides(r)
			return isCommitSHA(base) && r.URL.Query().Get("per_page") == "1"
		},
		key: func(r *http.Request) string {
			commit, merge := compareSides(r)
			return holdsKey(standInRepo(r), commit, merge)
		},
	},
	// Keyed by the repository: the reader's defaults memo (defaultBranchIn) and delivery.Branches'
	// cache, a linked repository under the one spelling the read walks it by
	// (comparisonReader.spellings).
	{
		name: defaultBranchRow, route: parityRepository,
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return repositoryKey(standInRepo(r)) },
	},
	// Keyed by the repository and the head commit: deriveCIResults' readAt (ciHeadKey), up to
	// ciCheckRunPages pages.
	{
		name: checkRunsRow, route: parityCheckRuns,
		pages: ciCheckRunPages, attempts: 1,
		key: func(r *http.Request) string { return checkRunsKey(standInRepo(r), r.PathValue("sha")) },
	},
	// Keyed by owner/repo: the key of githubapp.Client's repository cache (installationID).
	{
		name: installationRow, route: parityInstallation,
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return installationKey(standInRepo(r)) },
	},
	// Keyed by the installation id: githubapp.Client's grants cache (installationGrant).
	{
		name: grantRow, route: "GET /app/installations/{id}",
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return grantKey(r.PathValue("id")) },
	},
	// Keyed by the installation id: githubapp.Client's tokens, while the cached token is unexpired
	// (token).
	{
		name: tokenRow, route: parityToken,
		pages: 1, attempts: 1,
		key: func(r *http.Request) string { return tokenKey(r.PathValue("id")) },
	},
}

// pullKey is the key of a read of repo's pull request number.
func pullKey(repo, number string) string {
	return "pull request " + repo + "#" + number
}

// onBranchKey is the key of a compare read asking whether branch of repo carries sha.
func onBranchKey(repo, branch, sha string) string {
	return fmt.Sprintf("whether %s carries %s on %s", repo, sha, branch)
}

// holdsKey is the key of a compare read asking whether commit of repo holds merge.
func holdsKey(repo, commit, merge string) string {
	return fmt.Sprintf("whether %s's %s holds %s", repo, commit, merge)
}

// historyKeyOf is the key of a history read's compare of repo from base to head.
func historyKeyOf(repo, base, head string) string {
	return fmt.Sprintf("the history of %s from %s to %s", repo, base, head)
}

// repositoryKey is the key of a read of repo's default branch.
func repositoryKey(repo string) string {
	return "the repository " + repo
}

// checkRunsKey is the key of a read of the check runs at sha of repo.
func checkRunsKey(repo, sha string) string {
	return "the check runs of " + repo + " at " + sha
}

// installationKey is the key of the lookup of the installation covering repo.
func installationKey(repo string) string {
	return "the installation of " + repo
}

// grantKey is the key of a read of the grant of installation.
func grantKey(installation string) string {
	return "the grant of installation " + installation
}

// tokenKey is the key of the mint of a token of installation.
func tokenKey(installation string) string {
	return "a token of installation " + installation
}

// standInRepo is the repository a request to the stand-in names.
func standInRepo(r *http.Request) string {
	return r.PathValue("owner") + "/" + r.PathValue("repo")
}

// isCommitSHA is whether name is a commit, as a result's commit is spelled, and not a branch.
func isCommitSHA(name string) bool {
	return resultCommitSHA.MatchString(name)
}

// compareSides is the base and the head a compare read names.
func compareSides(r *http.Request) (string, string) {
	base, head, _ := strings.Cut(r.PathValue("basehead"), "...")
	return base, head
}

// rowOf is the row of the key table a request the stand-in served under route is of, and the key
// the row keys it by; a request of no row is keyed by its route and path.
func rowOf(route string, r *http.Request) (string, string) {
	for _, row := range dependencyKeys {
		if row.route == route && (row.applies == nil || row.applies(r)) {
			return row.name, row.key(r)
		}
	}
	return "", route + " " + r.URL.Path
}

// TestEveryGitHubRouteOfTheResultsReadHasAKeyRow is the inventory: a writer's full read of the
// fixture newKeyedFixture builds, which reaches every route of the key table, and in which every
// request the stand-in served is of a route a row names. The stand-in answers every route a read
// can ask under a route of its own, and every other request under none, so a route the read calls
// that no row names fails the test by name. The installation's grant is asked only where the grant
// cache is cold while the repository's installation is still cached and its token has lapsed:
// the stand-in mints tokens that lapse at once, and the test lets the grant go cold by a mint
// GitHub refuses for another repository, which forgets that repository and the grant alone
// (githubapp.Client.token), before the read. That read asks the grant once, however many tokens
// it mints.
//
// The control is a row taken out of dependencyKeys: the read's requests of its route then fail the
// test.
func TestEveryGitHubRouteOfTheResultsReadHasAKeyRow(t *testing.T) {
	t.Parallel()
	fixture := newKeyedFixture(t, true)
	fixture.coldGrant(t)
	_, requests := fixture.origin.read(t, fixture, discoveryWriter, "the full read")
	unrowed := map[string][]string{}
	reached := map[string]int{}
	for _, request := range requests {
		if request.row == "" {
			unrowed[request.route] = append(unrowed[request.route], request.key)
			continue
		}
		reached[request.row]++
	}
	for _, route := range slices.Sorted(maps.Keys(unrowed)) {
		t.Errorf("the read asked GitHub %s %d times (%v), and no row of the key table names that route", route, len(unrowed[route]), unrowed[route])
	}
	for _, row := range dependencyKeys {
		if reached[row.name] == 0 {
			t.Errorf("the read asked GitHub nothing of the row %q (%s), so the fixture does not reach every route of the table", row.name, row.route)
		}
	}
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
// GitHub lists (A3), so the read fetches its commit list, its read and its comparison once each.
//
// A process that reads after a writer's read stored what it learned fetches no key a stored fact
// answers. Two reads at once log the fetches of both together and assert no bound on them, since
// the stand-in cannot tell which read made a request. A read whose merge-time refresh of a pull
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
	t.Run("two reads at once", func(t *testing.T) {
		t.Parallel()
		fixture := newKeyedFixture(t, false)
		process := fixture.process(t, fixture.origin.rig.database)
		settleAndQuiesce(t, process.rig, process.documentClock)
		mark := fixture.github.mark()
		writer := process.start(t, fixture, discoveryWriter)
		readOnly := process.start(t, fixture, discoveryReadOnly)
		for _, answered := range []<-chan *httptest.ResponseRecorder{writer, readOnly} {
			if response := testwait.Receive(t, "a read of the two", answered); response.Code != http.StatusOK {
				t.Fatalf("a read of the two: status=%d body=%s", response.Code, response.Body.String())
			}
		}
		awaitBackgroundWrites(t, process.rig.served)
		ledger := ledgerOf(fixture.github.since(mark))
		for _, counted := range slices.SortedFunc(maps.Keys(ledger), keyedKey.compare) {
			t.Logf("the two reads together: %s: %s", counted.key, ledger[counted])
		}
	})
}

// wantOneFetchEach asserts that ledger fetched each key of row once, inside row's bounds, and that
// it fetched each of twice, the keys of row the fixture asks from two places.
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

// keyedKey is one key of one row of the key table, or of no row, whose row is "".
type keyedKey struct {
	row, key string
}

func (k keyedKey) compare(other keyedKey) int {
	return strings.Compare(k.row+"\x00"+k.key, other.row+"\x00"+other.key)
}

// keyedCount is what one key cost a read: its fetches, its requests, and each request that went
// past the bounds of its row (dependencyRow.pages, attempts).
type keyedCount struct {
	fetches, requests int
	past              []string
	// last is the key's last request, its page and the try of that page it was.
	last     *standInRequest
	attempts int
}

func (c *keyedCount) String() string {
	return fmt.Sprintf("%d fetches, %d requests", c.fetches, c.requests)
}

// ledgerOf counts requests, in the order the stand-in served them, by key: a request is a retry of
// the one before it where that one was the same page and the stand-in served it a fault
// delivery's retryGitHubPage asks again for (a 502 or a 504), the next page of the same fetch where
// the one before it was the page before and answered, and else the first request of a fetch of its
// own.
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

// dependencyRowNamed is the row of the key table named name, nil for none.
func dependencyRowNamed(name string) *dependencyRow {
	for index := range dependencyKeys {
		if dependencyKeys[index].name == name {
			return &dependencyKeys[index]
		}
	}
	return nil
}

// keyedGitHub is the stand-in GitHub of the fixture: parityRepo and parityLinkedRepo, each holding
// every commit, of installation 77, whose default branch is main, answering every route of the key
// table from its script, GET /repos/{owner}/{repo}/commits/{sha} with the commit itself under a
// route no row names, and every other request with a 404 under no route. It keeps every request
// it served, in order (standInRequest), keyed by the row of the key table it is of (rowOf).
type keyedGitHub struct {
	url string
	mu  sync.Mutex
	// pulls is the pull requests GitHub names for each commit, by pullsKey, a JSON array each;
	// a commit it does not name heads none.
	pulls map[string]string
	// merged is the pull requests GitHub answers a read of, by pullKey; any other is a 404.
	merged map[string]linkedMerge
	// histories is the open pull requests past the 250 commits GitHub lists, by pullKey: their
	// read, their commit list (the newest 250) and the compare of their base and head.
	histories map[string]keyedHistory
	// carries is each compare GitHub answers `behind`, by the key of its row; every other compare
	// answers `diverged`.
	carries map[string]bool
	// runs is the check runs GitHub lists at each head, by checkRunsKey, all on the first page.
	runs map[string][]map[string]any
	// faults is the status GitHub answers each next request of a key with, in order, in the
	// script's place.
	faults map[string][]int
	// lapsing makes every token GitHub mints lapse at once, inside the client's slack, so every
	// call mints one; refusals is how many of the next mints GitHub refuses with a 500.
	lapsing  bool
	refusals int
	served   []standInRequest
}

// standInRequest is one request the stand-in served: the row of the key table it is of ("" for
// none), the route it was served under, or its method and path where no route serves it, the key
// its row keys it by, the page it asked for (1 for a route that has none) and the status served.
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

// writeJSON writes body as JSON, or a 500 where it does not encode.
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
	mux := http.NewServeMux()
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
			fmt.Fprint(w, `[]`)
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
	g.url = githubtest.Server(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return g
}

// route serves pattern with serve, or with the fault the script holds for the request's key, and
// keeps the request with the status served.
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

// mark is where the requests served from now on begin (since).
func (g *keyedGitHub) mark() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.served)
}

// since is the requests served after mark, in order.
func (g *keyedGitHub) since(mark int) []standInRequest {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.served[mark:])
}

// requestedPage is the page a request asked for, 1 where it names none.
func requestedPage(r *http.Request) int {
	if page, err := strconv.Atoi(r.URL.Query().Get("page")); err == nil {
		return page
	}
	return 1
}

// statusKept is a response writer that keeps the status it was written with.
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

// The commits of the fixture.
const (
	// keyedHead is the head of pull request 41 of parityRepo, open and attributed to the issue.
	keyedHead = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
	// keyedMergedHead is the final head of pull request 51 of parityRepo, merged into main and
	// attributed to the issue, whose merge commit Dispatch does not hold until it reads the pull
	// request; keyedMerge is that merge commit.
	keyedMergedHead = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
	keyedMerge      = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
	// keyedLinkedHead is the head of pull request 7 of parityLinkedRepo, open, which only the
	// issue's link makes its own.
	keyedLinkedHead = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	// keyedUnheaded heads no pull request Dispatch stores; GitHub names pull request 62 of
	// parityRepo for it, open and headed there, whose title, body and branch name no issue. GitHub
	// names the same pull request for keyedBehind, a commit behind its head. Its history is 300
	// commits from keyedHistoryBase, past the 250 GitHub lists (keyedHistory).
	keyedUnheaded = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
	keyedBehind   = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
	// keyedHistoryBase is the base commit of pull request 62.
	keyedHistoryBase = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
	// keyedOnMain is a commit main carries, which holds keyedMerge; keyedOffMain is one main does
	// not carry.
	keyedOnMain  = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
	keyedOffMain = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
)

// keyedVerification is the fixture's Verification document: k1 and k3, two `before_merge` checks;
// c1 and c2, two checks CI proves, each by a run of its own; d1, a `default_branch` check; and m1,
// an `after_merge` check.
var keyedVerification = siblingChecks + "\n" + ciCheckBlock("c1", ciCheckKept) + "\n" +
	ciCheckBlock("c2", `negative_control="`+ciCheckNegativeControl+`" ci_check="go-vet"`) + "\n" +
	parityDefaultBranchCheck + "\n" + parityAfterMergeCheck

// keyedTwice is, by row of the key table, the keys the fixture's read asks from two places:
// keyedUnheaded's pull requests from k1's pass and k3's, and from the speculative read and its
// application; pull request 51 from d1's merge and m1's; pull request 62's commits, its read and
// its history from the answers of keyedUnheaded and keyedBehind, which name it at one head;
// whether main carries keyedOnMain from d1's speculative read and from m1, and whether it holds
// keyedMerge from d1 and m1; parityRepo's default branch from every place that reads it; the check
// runs at keyedHead from c1 and c2; the installation of parityRepo from each of its reads; and
// installation 77's token from parityRepo and parityLinkedRepo. Its grant is in no read's key: the
// installation lookup answers it.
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

// keyedStored is the keys a writer's read of the fixture leaves a stored fact for: pull request
// 62's row at keyedUnheaded, pull request 51's merge commit, main's answer for keyedOnMain and
// keyedOffMain (branch_commits) and keyedOnMain's for keyedMerge (commit_holds).
var keyedStored = []string{
	pullsKey(parityRepo, keyedUnheaded),
	pullKey(parityRepo, "51"),
	onBranchKey(parityRepo, "main", keyedOnMain),
	onBranchKey(parityRepo, "main", keyedOffMain),
	holdsKey(parityRepo, keyedOnMain, keyedMerge),
}

// keyedFixture is one Dispatch of the key table's tests: its identity (the clock, the caller and
// what the stub broker says of the writer's and the read-only token), its stand-in GitHub, the
// process the fixture was built through, and the issue.
type keyedFixture struct {
	identity *parityPair
	github   *keyedGitHub
	origin   keyedProcess
	issue    string
}

// keyedProcess is one Dispatch process of a fixture: its server with the stub broker, and the fake
// clock its document service runs on.
type keyedProcess struct {
	rig           *brokerTokenRig
	documentClock *clocktest.Fake
}

// newKeyedFixture builds the fixture, its tokens lapsing at once where lapsing says. The issue, of
// parityRepo, holds pull request 41 open at keyedHead, pull request 51 merged into main at
// keyedMergedHead, and links pull request 7 of parityLinkedRepo, open at keyedLinkedHead. It holds
// k1's passes at keyedBehind, keyedUnheaded and keyedHead, k3's at keyedUnheaded, d1's at
// keyedOffMain and keyedOnMain and m1's at keyedOnMain. Once they are recorded, with GitHub naming no
// pull request for any commit, GitHub names pull request 62 for keyedUnheaded and keyedBehind, an
// open pull request of 300 commits, keyedBehind the one before its head, whose list GitHub cuts at
// its newest 250, so its attribution reads its whole history (delivery's attributeHead), and
// answers the first read of keyedUnheaded's pull requests 502; answers pull request 51 merged as
// keyedMerge; carries keyedOnMain on main, holding keyedMerge; and lists a passing c1 run at
// keyedHead.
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

// The commits of newRefreshedPullFixture: the final head of its pull request 52, the merge
// commit 52 merged as, the commit of k1's pass, which 52 carries behind its head, and the base
// commit 52's history is compared from where it is past the 250 commits GitHub lists.
const (
	refreshedPullHead     = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
	refreshedPullMerge    = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
	refreshedResultCommit = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
	refreshedHistoryBase  = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
)

// newRefreshedPullFixture builds a Dispatch on the key table's stand-in whose issue, of
// parityRepo, holds pull requests 51 and 52 merged into main and none open, and k1's pass at
// refreshedResultCommit. 52's row holds no time of merge and was judged by the rule before this
// build's, so a read that orders the two refreshes it from GitHub (refreshMerge). Once the pass is
// recorded, GitHub answers 52 merged at refreshedPullHead, titled with no issue's key, and names
// it for refreshedResultCommit, so the refresh of 52 and the discovery of the pass's commit both
// attribute it from its commit messages (delivery's attributeHead). Where pastTheList, 52 holds
// 300 commits from refreshedHistoryBase, refreshedResultCommit the one before its head, past the
// 250 GitHub lists (A3), so each attribution reads its whole history.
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

// process is a Dispatch process of the fixture on database, or on a database of its own where
// database is nil: a server whose GitHub client, default-branch cache and claims start empty, on
// the fixture's clock, stand-in and stub broker answers.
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

// coldGrant lets the origin process's grant of installation 77 go cold while its installation of
// parityRepo stays cached: GitHub refuses the mint of a token for another repository of that
// installation, and the client forgets that repository and the grant (githubapp.Client.token).
func (f *keyedFixture) coldGrant(t *testing.T) {
	t.Helper()
	f.github.mu.Lock()
	f.github.refusals = 1
	f.github.mu.Unlock()
	if _, err := f.origin.rig.deps.GitHub.RepositoryToken(t.Context(), "acme", "elsewhere"); err == nil {
		t.Fatal("GitHub minted the token for acme/elsewhere it was to refuse")
	}
}

// read is one read of the fixture's issue's results by caller on this process, once every
// settlement and background write has landed, and the requests it made of the stand-in, in order.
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

// start begins one read of the fixture's issue's results by caller on this process, on a goroutine
// of its own, and answers where its response arrives.
func (p keyedProcess) start(t *testing.T, f *keyedFixture, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := f.identity.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+f.issue+"/results", caller.token, nil)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response <- p.rig.serve(request)
	}()
	return response
}
