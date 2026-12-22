//go:build e2e

package main

// The main step's GitHub for TestTheServerAtBootReadsNoCIOfTwoHeadsNoEventReached, and the objects
// it and the lane carry: the repository, its two pull requests, the recorded re-run suites S, P and
// N, and GitHub's run, suite, workflow-run and status bodies.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The repository both heads are of, as production's settings name it, its installation of the App,
// and the merge window's second repository, which holds no pull request of the run.
const bootReadsOwner = "cybermonklabs"
const bootReadsName = "legion"
const bootReadsRepo = bootReadsOwner + "/" + bootReadsName
const bootReadsRepoPath = "/repos/" + bootReadsRepo
const bootReadsRepoID = 650001
const bootReadsInstallation = 79
const bootReadsOtherRepo = "example/deployment"
const bootReadsOtherRepoID = 650002
const bootReadsOtherInstallation = 80

// bootReadsAppID is the App production's settings run as (DISPATCH_APP_ID), the author of the
// merge window's own check runs.
const bootReadsAppID = 5341305

// bootReadsActionsApp is GitHub Actions' App, of every run the run delivers.
const bootReadsActionsApp = 15368

// bootReadsProject is the project of both issues, whose default repository is bootReadsRepo.
const bootReadsProject = "LGN"

// bootReadsBaseSHA is the commit the base branch main points at.
const bootReadsBaseSHA = "0123456789abcdef0123456789abcdef01234567"

// The two heads no event reached.
var bootReadsH1 = strings.Repeat("a1", 20)
var bootReadsH2 = strings.Repeat("b2", 20)

// The two status contexts of H1: the one the lane carries markers of, and the one a lane gap leaves
// incomplete.
const bootReadsMarked = "ci/marked"
const bootReadsGapped = "ci/gapped"

// The merge-group head, which no pull request names, and its context the lane gap leaves incomplete.
var bootReadsMergeGroupHead = strings.Repeat("e5", 20)

const bootReadsMergeGrouped = "ci/merge-group"

// The ids of suites A, U and W and their runs and workflow runs, and the bases the recorded suites
// S, P and N are renumbered into (bootReadsRenumber), so no two objects of the run share an id.
const bootReadsSuiteA int64 = 61001
const bootReadsWorkflowA int64 = 62001
const bootReadsRunR1 int64 = 63001
const bootReadsSuiteU int64 = 61002
const bootReadsWorkflowU int64 = 62002
const bootReadsRunR2 int64 = 63002
const bootReadsSuiteW int64 = 61006
const bootReadsWorkflowW int64 = 62006
const bootReadsRunR3 int64 = 63006
const bootReadsRunW2 int64 = 63007
const bootReadsBaseS int64 = 71_000_000
const bootReadsBaseP int64 = 73_000_000
const bootReadsBaseN int64 = 75_000_000

// R0, of suite Z and its workflow run, is the one check run published before the server's first
// bind: dispatch-ci starts at the stream's next sequence, so none of the three may reach the record.
const bootReadsSuiteZ int64 = 61000
const bootReadsWorkflowZ int64 = 62000
const bootReadsRunR0 int64 = 63000

// The names of R1, R2, R3 and w2. H1's issue checks the name of R2 (bootReadsVerification).
const bootReadsNameR1 = "build"
const bootReadsNameR2 = "unit"
const bootReadsNameR3 = "docs"
const bootReadsNameW2 = "docs-links"

// bootReadsSecondAttempt divides the recorded full re-run's earlier runs: its first attempt ran
// from 22:35 to 22:37 and its second from 22:44, and its third, the listing's latest, is left out.
// It is a recorded time, so the run shifts it as it shifts the recordings (bootReadsRecordedEpoch).
var bootReadsSecondAttempt = time.Date(2026, 12, 18, 22, 40, 0, 0, time.UTC)

// bootReadsRecordedEpoch is before every GitHub time the three recorded suites hold (from 21:45 on
// 2026-12-18). The main step moves each recorded time by the span from it to the step's base, so
// the recordings' order and spacing stay and every recorded fact falls after the lane's activation.
var bootReadsRecordedEpoch = time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC)

// bootReadsPull is one open pull request of the main step.
type bootReadsPull struct {
	// number, head and branch are the pull request's.
	number int
	// head is its head commit.
	head string
	// branch is its head branch.
	branch string
	// issue and title are its issue's.
	issue string
	// title is the issue's title.
	title string
	// eventAgo is how long ago its pull request event came, zero for none.
	eventAgo time.Duration
}

// bootReadsPulls are the main step's two pull requests: H1's, whose event came 11 minutes ago, and
// H2's, with no event time.
var bootReadsPulls = []bootReadsPull{
	{number: 101, head: bootReadsH1, branch: "feature-h1", issue: "LGN-1", title: "The head the lane reaches", eventAgo: 11 * time.Minute},
	{number: 102, head: bootReadsH2, branch: "feature-h2", issue: "LGN-2", title: "The head nothing reaches"},
}

// bootReadsAnswer is the fake's answer to one request: its status and body.
type bootReadsAnswer struct {
	status int
	body   string
}

// write answers a request with a.
func (a bootReadsAnswer) write(w http.ResponseWriter) {
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

// bootReadsGitHub is the main step's GitHub: the App's installations and tokens, the window's open
// lists, rules and its own check runs, the CI-results repair's listings, the rate reading's reads,
// the objects the repair owes, and the GraphQL reads of ci/marked at H1, each held until the run
// hands it its answer. Every other request is answered 404.
type bootReadsGitHub struct {
	// t is the run's test.
	t *testing.T
	// counter is the fake's server, which keeps each request it takes with its kind and User-Agent.
	counter *githubtest.Counter
	// held hands each GraphQL read of ci/marked at H1 its answer, in order.
	held chan bootReadsAnswer
	// mu guards the fields below.
	mu sync.Mutex
	// answers are GitHub's answers of the objects the repair owes, by path and query.
	answers map[string]bootReadsAnswer
	// statusReads counts the GraphQL reads of ci/marked at H1.
	statusReads int
	// statusQueries are the GraphQL reads of a status context the fake took, in order.
	statusQueries []bootReadsStatusQuery
	// queries are the GraphQL queries the fake took, in order.
	queries []string
	// created are the check runs Dispatch created, by id.
	created map[int64]map[string]any
	// nextRun is the id of the next check run Dispatch creates.
	nextRun int64
}

func newBootReadsGitHub(t *testing.T) *bootReadsGitHub {
	g := &bootReadsGitHub{t: t, held: make(chan bootReadsAnswer, 1), answers: map[string]bootReadsAnswer{}, created: map[int64]map[string]any{},
		nextRun: 990_000_001}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

// set answers path, with its query where it has one, with value.
func (g *bootReadsGitHub) set(path string, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		g.t.Fatalf("encode the answer of %s: %v", path, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[path] = bootReadsAnswer{status: http.StatusOK, body: string(body)}
}

// awaitStatusRead waits until the fake has taken n GraphQL reads of ci/marked at H1.
func (g *bootReadsGitHub) awaitStatusRead(n int) {
	g.t.Helper()
	bootReadsAwait(g.t, fmt.Sprintf("GraphQL read %d of %s at H1", n, bootReadsMarked), func() (string, bool) {
		g.mu.Lock()
		defer g.mu.Unlock()
		return fmt.Sprintf("%d reads", g.statusReads), g.statusReads >= n
	})
}

// answerStatus hands the GraphQL read of ci/marked at H1 the fake holds its answer: status, with
// value.
func (g *bootReadsGitHub) answerStatus(status int, value any) {
	g.t.Helper()
	g.held <- bootReadsAnswer{status: status, body: bootReadsJSON(g.t, value)}
}

// bootReadsStatusQuery is one GraphQL read of a status context: its commit, its context and the
// User-Agent that sent it.
type bootReadsStatusQuery struct {
	oid, context, userAgent string
}

// statusContextQueries are the GraphQL reads of a status context the fake took, in order.
func (g *bootReadsGitHub) statusContextQueries() []bootReadsStatusQuery {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.statusQueries)
}

// statusContext answers a GraphQL read of one commit status context: the read of ci/marked at H1
// with the answer the run hands it, held until then, and any other as GraphQL answers a commit that
// holds no such status.
func (g *bootReadsGitHub) statusContext(w http.ResponseWriter, r *http.Request, variables map[string]any) {
	oid, _ := variables["oid"].(string)
	name, _ := variables["context"].(string)
	held := oid == bootReadsH1 && name == bootReadsMarked
	g.mu.Lock()
	g.statusQueries = append(g.statusQueries, bootReadsStatusQuery{oid: oid, context: name, userAgent: r.UserAgent()})
	if held {
		g.statusReads++
	}
	g.mu.Unlock()
	if !held {
		bootReadsWrite(w, http.StatusOK, bootReadsStatusContextAnswer("", time.Time{}, nil))
		return
	}
	select {
	case answer := <-g.held:
		answer.write(w)
	case <-r.Context().Done():
	}
}

// bootReadsStatusContextAnswer is GraphQL's answer to a read of ci/marked: the context in state,
// created at createdAt, by creator (nil for none), or a null context where state is "".
func bootReadsStatusContextAnswer(state string, createdAt time.Time, creator map[string]any) map[string]any {
	var found any
	if state != "" {
		found = map[string]any{"context": bootReadsMarked, "state": strings.ToUpper(state), "description": state + " " + bootReadsMarked,
			"targetUrl": "https://ci.example/" + bootReadsMarked, "createdAt": bootReadsGitHubTime(createdAt), "creator": creator}
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"status": map[string]any{"context": found}}}}}
}

// bootReadsJSON is value encoded.
func bootReadsJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return string(body)
}

// approvalQueries are how many GraphQL queries the fake took that list open pull requests asking
// each one's approval check, and how many ask for check suites at all.
func (g *bootReadsGitHub) approvalQueries() (lists, suites int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, query := range g.queries {
		if strings.Contains(query, "pullRequests(states:OPEN") && strings.Contains(query, "approvalCheck:") {
			lists++
		}
		if strings.Contains(query, "checkSuites") {
			suites++
		}
	}
	return lists, suites
}

// ownCheckRead reports whether r is the merge window's read of Dispatch's own check runs: of one of
// its own check names at a head, or of a run Dispatch created.
func (g *bootReadsGitHub) ownCheckRead(r githubtest.Request) bool {
	if r.Method != http.MethodGet || r.Kind != githubtest.CheckRuns || r.UserAgent == ciRepairUserAgent {
		return false
	}
	_, rest, ok := bootReadsSplitRepoPath(r.Path)
	if !ok {
		return false
	}
	if strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs") {
		query, _ := url.ParseQuery(r.Query)
		name := query.Get("check_name")
		return name == mergewindow.CheckRunName || name == mergewindow.OrderCheckRunName || name == mergewindow.BotCheckRunName
	}
	if id, found := strings.CutPrefix(rest, "/check-runs/"); found {
		n, err := strconv.ParseInt(id, 10, 64)
		g.mu.Lock()
		defer g.mu.Unlock()
		_, made := g.created[n]
		return err == nil && made
	}
	return false
}

func (g *bootReadsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	bootReadsRateHeaders(w.Header(), 5000)
	path := r.URL.Path
	switch {
	case r.Method == http.MethodGet && path == "/app":
		bootReadsWrite(w, http.StatusOK, map[string]any{"id": bootReadsAppID, "slug": "dispatch", "name": "Dispatch"})
	case r.Method == http.MethodGet && path == "/app/installations":
		bootReadsWrite(w, http.StatusOK, []any{bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner)})
	case r.Method == http.MethodGet && path == "/app/hook/deliveries":
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", bootReadsInstallation):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsInstallation, bootReadsOwner))
	case r.Method == http.MethodGet && path == fmt.Sprintf("/app/installations/%d", bootReadsOtherInstallation):
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(bootReadsOtherInstallation, "example"))
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		bootReadsMint(g.t, w, r)
	case r.Method == http.MethodGet && path == "/installation/repositories":
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{bootReadsRepositoryObject(bootReadsRepo)}})
	case r.Method == http.MethodGet && path == "/rate_limit":
		bootReadsWrite(w, http.StatusOK, bootReadsRateLimit(5000))
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	default:
		g.repository(w, r)
	}
}

// repository answers a request under /repos/{owner}/{name} of one of the window's repositories.
func (g *bootReadsGitHub) repository(w http.ResponseWriter, r *http.Request) {
	repo, rest, ok := bootReadsSplitRepoPath(r.URL.Path)
	installation, owner := int64(bootReadsInstallation), bootReadsOwner
	if repo == bootReadsOtherRepo {
		installation, owner = bootReadsOtherInstallation, "example"
	}
	switch {
	case !ok || (repo != bootReadsRepo && repo != bootReadsOtherRepo):
		bootReadsNotFound(w)
	case r.Method == http.MethodGet && rest == "/installation":
		bootReadsWrite(w, http.StatusOK, bootReadsInstallationObject(installation, owner))
	case r.Method == http.MethodGet && rest == "":
		bootReadsWrite(w, http.StatusOK, bootReadsRepositoryObject(repo))
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/rules/branches/"):
		bootReadsWrite(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/actions/workflows") && strings.HasSuffix(rest, "/runs"):
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/actions/workflows"):
		bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": 0, "workflows": []any{}})
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/pulls/"):
		g.pull(w, repo, strings.TrimPrefix(rest, "/pulls/"))
	case r.Method == http.MethodPost && rest == "/check-runs":
		g.createRun(w, r)
	case r.Method == http.MethodPatch && strings.HasPrefix(rest, "/check-runs/"):
		g.patchRun(w, r, strings.TrimPrefix(rest, "/check-runs/"))
	case r.Method == http.MethodGet && strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs") && r.URL.Query().Get("check_name") != "":
		g.ownRuns(w, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-runs"), r.URL.Query().Get("check_name"))
	default:
		g.answer(w, r)
	}
}

// answer answers a read of an object the repair owes, or of a check run Dispatch created, and 404
// for any other.
func (g *bootReadsGitHub) answer(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Path
	if r.URL.RawQuery != "" {
		key += "?" + r.URL.RawQuery
	}
	g.mu.Lock()
	answer, owed := g.answers[key]
	var run map[string]any
	if id, found := strings.CutPrefix(r.URL.Path, bootReadsRepoPath+"/check-runs/"); found && r.Method == http.MethodGet {
		if n, err := strconv.ParseInt(id, 10, 64); err == nil {
			run = g.created[n]
		}
	}
	g.mu.Unlock()
	switch {
	case owed && r.Method == http.MethodGet:
		answer.write(w)
	case run != nil:
		bootReadsWrite(w, http.StatusOK, run)
	default:
		bootReadsNotFound(w)
	}
}

// createRun answers the merge window's create of a check run, keeping it.
func (g *bootReadsGitHub) createRun(w http.ResponseWriter, r *http.Request) {
	run := map[string]any{}
	if err := json.NewDecoder(r.Body).Decode(&run); err != nil {
		g.t.Errorf("decode a check run create: %v", err)
	}
	g.mu.Lock()
	id := g.nextRun
	g.nextRun++
	run["id"], run["app"] = id, map[string]any{"id": bootReadsAppID, "slug": "dispatch"}
	g.created[id] = run
	g.mu.Unlock()
	bootReadsWrite(w, http.StatusCreated, run)
}

// patchRun answers the merge window's change of check run id, keeping it.
func (g *bootReadsGitHub) patchRun(w http.ResponseWriter, r *http.Request, id string) {
	change := map[string]any{}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		g.t.Errorf("decode a check run change: %v", err)
	}
	n, _ := strconv.ParseInt(id, 10, 64)
	g.mu.Lock()
	run, made := g.created[n]
	if made {
		maps.Copy(run, change)
		run["id"] = n
	}
	g.mu.Unlock()
	if !made {
		bootReadsNotFound(w)
		return
	}
	bootReadsWrite(w, http.StatusOK, run)
}

// ownRuns answers the merge window's read of its own check runs named name at head.
func (g *bootReadsGitHub) ownRuns(w http.ResponseWriter, head, name string) {
	g.mu.Lock()
	runs := []any{}
	for _, id := range slices.Sorted(maps.Keys(g.created)) {
		if run := g.created[id]; run["head_sha"] == head && run["name"] == name {
			runs = append(runs, run)
		}
	}
	g.mu.Unlock()
	bootReadsWrite(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs})
}

// pull answers a read of pull request number of repo: open at its head, 404 for one the run does
// not hold.
func (g *bootReadsGitHub) pull(w http.ResponseWriter, repo, number string) {
	for _, pull := range bootReadsPulls {
		if repo == bootReadsRepo && number == strconv.Itoa(pull.number) {
			bootReadsWrite(w, http.StatusOK, map[string]any{"number": pull.number, "state": "open", "title": pull.issue + ": " + pull.title,
				"draft": false, "merged": false, "mergeable": true, "mergeable_state": "clean", "user": map[string]any{"login": "alice"}, "labels": []any{},
				"head": map[string]any{"sha": pull.head, "ref": pull.branch, "repo": map[string]any{"full_name": repo}},
				"base": map[string]any{"sha": bootReadsBaseSHA, "ref": "main", "repo": map[string]any{"full_name": repo}}})
			return
		}
	}
	bootReadsNotFound(w)
}

// graphQL answers the merge window's queue, open-list and numbered pull request queries: each
// repository's base, no queue entry, and the run's two pull requests of bootReadsRepo, open with no
// review, and, where asked, no run of the approval check.
func (g *bootReadsGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	g.mu.Lock()
	g.queries = append(g.queries, body.Query)
	g.mu.Unlock()
	if strings.Contains(body.Query, "context(name:") {
		g.statusContext(w, r, body.Variables)
		return
	}
	owner, _ := body.Variables["owner"].(string)
	name, _ := body.Variables["name"].(string)
	repo := owner + "/" + name
	var pulls []bootReadsPull
	if repo == bootReadsRepo {
		pulls = bootReadsPulls
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	page := map[string]any{"hasNextPage": false, "endCursor": ""}
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = map[string]any{"nameWithOwner": repo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": bootReadsBaseSHA}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": page, "nodes": []any{}}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		nodes := []any{}
		for _, pull := range pulls {
			nodes = append(nodes, bootReadsPullNode(pull, repo, body.Query))
		}
		data["repository"] = map[string]any{"nameWithOwner": repo, "pullRequests": map[string]any{"pageInfo": page, "nodes": nodes}}
	default:
		repository := map[string]any{"nameWithOwner": repo}
		for i := 0; ; i++ {
			n, asked := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !asked {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			repository[alias] = nil
			for _, pull := range pulls {
				if float64(pull.number) == n {
					repository[alias] = bootReadsPullNode(pull, repo, body.Query)
				}
			}
		}
		data["repository"] = repository
	}
	bootReadsWrite(w, http.StatusOK, map[string]any{"data": data})
}

// bootReadsPullNode is pull as the window's queries read a pull request of repo: open, with no label
// and no review, and, where query asks for the approval check, no suite of it at the head.
func bootReadsPullNode(pull bootReadsPull, repo, query string) map[string]any {
	node := map[string]any{"number": pull.number, "state": "OPEN", "headRefOid": pull.head, "headRefName": pull.branch, "baseRefName": "main"}
	node["isCrossRepository"], node["isDraft"], node["isInMergeQueue"], node["stack"] = false, false, false, nil
	node["title"], node["labels"] = pull.issue+": "+pull.title, map[string]any{"nodes": []any{}}
	if strings.Contains(query, "latestOpinionatedReviews(") {
		node["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": []any{}}
	}
	if strings.Contains(query, "approvalCheck:") {
		suites := map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		node["approvalCheck"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": pull.head, "checkSuites": suites}}}}
	}
	_ = repo
	return node
}

// bootReadsRecorded is one recorded suite of GitHub's REST answers
// (scripts/fixtures/github/recorded/suite-*.json).
type bootReadsRecorded struct {
	// suite is GitHub's answer of the suite.
	suite map[string]any
	// latest and all are its filter=latest and filter=all listings' runs.
	latest, all []map[string]any
}

// bootReadsLoad reads the recorded suite name, its numbers kept and each GitHub time it holds (a
// string under a key ending in _at) moved by shift.
func bootReadsLoad(t *testing.T, name string, shift time.Duration) bootReadsRecorded {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "scripts", "fixtures", "github", "recorded", name))
	if err != nil {
		t.Fatalf("read the recorded %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	body := map[string]any{}
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode the recorded %s: %v", name, err)
	}
	bootReadsShiftTimes(t, body, shift)
	runs := func(member string) []map[string]any {
		listing, _ := body[member].(map[string]any)
		listed, _ := listing["check_runs"].([]any)
		out := make([]map[string]any, 0, len(listed))
		for _, run := range listed {
			if object, ok := run.(map[string]any); ok {
				out = append(out, object)
			}
		}
		return out
	}
	suite, _ := body["suite"].(map[string]any)
	recorded := bootReadsRecorded{suite: suite, latest: runs("latest"), all: runs("all")}
	if suite == nil || len(recorded.latest) == 0 || len(recorded.all) <= len(recorded.latest) {
		t.Fatalf("the recorded %s holds no suite, or no attempt before its newest", name)
	}
	return recorded
}

// bootReadsShiftTimes moves by shift each GitHub time value holds, at any depth: a string under a
// key ending in _at, or null left null.
func bootReadsShiftTimes(t *testing.T, value any, shift time.Duration) {
	t.Helper()
	switch held := value.(type) {
	case map[string]any:
		for key, inner := range held {
			if text, isText := inner.(string); isText && strings.HasSuffix(key, "_at") {
				at, err := time.Parse(time.RFC3339, text)
				if err != nil {
					t.Fatalf("the recorded %s %q is no GitHub time: %v", key, text, err)
				}
				held[key] = bootReadsGitHubTime(at.Add(shift))
				continue
			}
			bootReadsShiftTimes(t, inner, shift)
		}
	case []any:
		for _, inner := range held {
			bootReadsShiftTimes(t, inner, shift)
		}
	}
}

// bootReadsNumber is value, a number the recorded JSON holds.
func bootReadsNumber(t *testing.T, value any) int64 {
	t.Helper()
	number, ok := value.(json.Number)
	if !ok {
		t.Fatalf("%v is no number", value)
	}
	n, err := number.Int64()
	if err != nil {
		t.Fatalf("%v is no whole number: %v", value, err)
	}
	return n
}

// bootReadsParse is value, a GitHub time the recorded JSON holds, or the zero time for null.
func bootReadsParse(t *testing.T, value any) time.Time {
	t.Helper()
	if value == nil {
		return time.Time{}
	}
	text, _ := value.(string)
	parsed, err := time.Parse(time.RFC3339, text)
	if err != nil {
		t.Fatalf("%v is no GitHub time: %v", value, err)
	}
	return parsed
}

// bootReadsRenumber is the recorded id renumbered into base: the scrub numbers a recorded suite's
// ids from 1000001, the same in each suite.
func bootReadsRenumber(t *testing.T, base, id int64) int64 {
	t.Helper()
	if id <= 1_000_000 || id >= 2_000_000 {
		t.Fatalf("the recorded id %d is outside the scrub's numbering", id)
	}
	return base + id - 1_000_000
}

// bootReadsRerun is one re-run suite of the main step, attempt 2 of its workflow run.
type bootReadsRerun struct {
	// name is what the run calls it: S, P or N.
	name string
	// suite and workflowRun are its ids.
	suite, workflowRun int64
	// runs are each attempt's runs, rewritten to H1, GitHub Actions and the run's repository.
	runs [2][]map[string]any
	// ids are each attempt's run ids, in runs' order.
	ids [2][]int64
	// started and updated are each attempt's run_started_at and updated_at.
	started, updated [2]time.Time
	// completed is the updated_at of its attempt-2 completion.
	completed time.Time
	// count is its latest_check_runs_count.
	count int
	// conclusion is its newest attempt's.
	conclusion string
	// withheld is the attempt-2 run whose check_run delivery is withheld, 0 for none.
	withheld int64
	// jobs says whether the workflow_job deliveries of its attempt-2 runs are fed.
	jobs bool
}

// buildReruns builds S, P and N from the recorded suites, each recorded time moved by the span from
// bootReadsRecordedEpoch to the run's base.
func (s *bootReadsServer) buildReruns() {
	t := s.t
	t.Helper()
	shift := s.base.Sub(bootReadsRecordedEpoch)
	full := bootReadsLoad(t, "suite-full-rerun-136214116973.json", shift)
	newest := bootReadsRecordedIDs(t, full.latest)
	var first, second []map[string]any
	for _, run := range full.all {
		switch {
		case slices.Contains(newest, bootReadsNumber(t, run["id"])):
		case bootReadsParse(t, run["started_at"]).Before(bootReadsSecondAttempt.Add(shift)):
			first = append(first, run)
		default:
			second = append(second, run)
		}
	}
	if len(first) != 9 || len(second) != 9 {
		t.Fatalf("the recorded full re-run's first two attempts hold %d and %d runs, want 9 each", len(first), len(second))
	}
	s.short = bootReadsRerunOf(t, "S", full, bootReadsBaseS, first, second, len(second), "success", time.Time{})
	s.short.jobs = true
	s.short.withheld = bootReadsWithheld(t, first, second, bootReadsBaseS)

	partial := bootReadsLoad(t, "suite-partial-rerun-136193127280.json", shift)
	earlier, latest := bootReadsAttempts(t, partial)
	s.partial = bootReadsRerunOf(t, "P", partial, bootReadsBaseP, earlier, latest, int(bootReadsNumber(t, partial.suite["latest_check_runs_count"])),
		"success", bootReadsParse(t, partial.suite["updated_at"]))
	s.partial.jobs = true

	failed := bootReadsLoad(t, "suite-failed-rerun-136210303757.json", shift)
	earlier, latest = bootReadsAttempts(t, failed)
	s.unplaced = bootReadsRerunOf(t, "N", failed, bootReadsBaseN, earlier, latest, int(bootReadsNumber(t, failed.suite["latest_check_runs_count"])),
		"failure", bootReadsParse(t, failed.suite["updated_at"]))
	for _, rerun := range []bootReadsRerun{s.short, s.partial, s.unplaced} {
		t.Logf("suite %s %d: attempt 1 started %s with %d runs, attempt 2 started %s with %d runs, count %d, completed %s, withheld run %d, jobs fed %t",
			rerun.name, rerun.suite, rerun.started[0].Format(time.RFC3339), len(rerun.runs[0]), rerun.started[1].Format(time.RFC3339), len(rerun.runs[1]),
			rerun.count, rerun.completed.Format(time.RFC3339), rerun.withheld, rerun.jobs)
	}
}

// bootReadsRecordedIDs are runs' ids.
func bootReadsRecordedIDs(t *testing.T, runs []map[string]any) []int64 {
	t.Helper()
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = bootReadsNumber(t, run["id"])
	}
	return ids
}

// bootReadsAttempts are recorded's attempt-1 runs, every run its latest listing leaves out, and its
// attempt-2 runs, the latest listing's: a suite of two attempts.
func bootReadsAttempts(t *testing.T, recorded bootReadsRecorded) (earlier, latest []map[string]any) {
	t.Helper()
	newest := bootReadsRecordedIDs(t, recorded.latest)
	for _, run := range recorded.all {
		if !slices.Contains(newest, bootReadsNumber(t, run["id"])) {
			earlier = append(earlier, run)
		}
	}
	if len(earlier)+len(recorded.latest) != len(recorded.all) {
		t.Fatalf("the recorded latest listing names a run the all listing does not")
	}
	return earlier, recorded.latest
}

// bootReadsWithheld is the attempt-2 run of S whose check_run delivery is withheld: the first
// whose name attempt 1 used too. It fails the run where no attempt-1 run has a name attempt 2 has
// no run of.
func bootReadsWithheld(t *testing.T, first, second []map[string]any, base int64) int64 {
	t.Helper()
	earlier, later := map[string]bool{}, map[string]bool{}
	for _, run := range first {
		earlier[fmt.Sprint(run["name"])] = true
	}
	for _, run := range second {
		later[fmt.Sprint(run["name"])] = true
	}
	if !slices.ContainsFunc(slices.Collect(maps.Keys(earlier)), func(name string) bool { return !later[name] }) {
		t.Fatal("attempt 1 of the recorded full re-run holds no run of a name attempt 2 has no run of")
	}
	for _, run := range second {
		if earlier[fmt.Sprint(run["name"])] {
			return bootReadsRenumber(t, base, bootReadsNumber(t, run["id"]))
		}
	}
	t.Fatal("no attempt-2 run of the recorded full re-run has a name attempt 1 used")
	return 0
}

// bootReadsRerunOf is the re-run name of recorded, renumbered into base: first its attempt-1 runs
// and second its attempt-2 runs, count its latest_check_runs_count, conclusion its newest attempt's,
// and completed its completion's updated_at, where the zero time is a minute after its last run
// completed. Each attempt starts at its earliest run, attempt 2 a minute after attempt 1 where
// GitHub copied runs of attempt 1 into it.
func bootReadsRerunOf(t *testing.T, name string, recorded bootReadsRecorded, base int64, first, second []map[string]any, count int,
	conclusion string, completed time.Time) bootReadsRerun {
	t.Helper()
	r := bootReadsRerun{name: name, suite: bootReadsRenumber(t, base, bootReadsNumber(t, recorded.suite["id"])), workflowRun: base + 900_000,
		count: count, conclusion: conclusion}
	for attempt, runs := range [2][]map[string]any{first, second} {
		for _, run := range runs {
			id := bootReadsRenumber(t, base, bootReadsNumber(t, run["id"]))
			r.runs[attempt] = append(r.runs[attempt], r.rewrite(run, id))
			r.ids[attempt] = append(r.ids[attempt], id)
			started, done := bootReadsParse(t, run["started_at"]), bootReadsParse(t, run["completed_at"])
			if r.started[attempt].IsZero() || started.Before(r.started[attempt]) {
				r.started[attempt] = started
			}
			if done.After(r.updated[attempt]) {
				r.updated[attempt] = done
			}
		}
	}
	if !r.started[1].After(r.started[0]) {
		r.started[1] = r.started[0].Add(time.Minute)
	}
	for attempt := range r.updated {
		if !r.updated[attempt].After(r.started[attempt]) {
			r.updated[attempt] = r.started[attempt].Add(time.Minute)
		}
	}
	r.completed = completed
	if r.completed.IsZero() {
		r.completed = r.updated[1].Add(time.Minute)
	}
	if !r.completed.After(r.started[1]) || count != len(second) {
		t.Fatalf("suite %s completes at %s, attempt 2 started %s, count %d of %d attempt-2 runs: want a completion after attempt 2's start and a count of its runs",
			name, r.completed, r.started[1], count, len(second))
	}
	return r
}

// rewrite is run, renumbered id, at H1, of GitHub Actions and the run's repository, in r.
func (r bootReadsRerun) rewrite(run map[string]any, id int64) map[string]any {
	out := maps.Clone(run)
	out["id"], out["head_sha"], out["app"] = id, bootReadsH1, bootReadsActions()
	out["check_suite"] = map[string]any{"id": r.suite}
	out["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", bootReadsRepo, r.workflowRun, id)
	out["details_url"] = out["html_url"]
	out["url"] = fmt.Sprintf("https://api.github.com%s/check-runs/%d", bootReadsRepoPath, id)
	return out
}

// workflowRunObject is attempt of r's workflow run, completed.
func (r bootReadsRerun) workflowRunObject(attempt int) map[string]any {
	conclusion := "failure"
	if attempt == 2 {
		conclusion = r.conclusion
	}
	return bootReadsWorkflowRunObject(bootReadsH1, r.workflowRun, r.suite, attempt, conclusion, r.started[attempt-1], r.updated[attempt-1])
}

// suiteObject is r completed by its attempt 2.
func (r bootReadsRerun) suiteObject() map[string]any {
	return bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, r.suite, r.count, r.conclusion, r.started[0], r.completed)
}

// job is the workflow job of run, id id, of r's attempt 2.
func (r bootReadsRerun) job(run map[string]any, id int64) map[string]any {
	job := map[string]any{"id": id, "run_id": r.workflowRun, "run_attempt": 2, "head_sha": bootReadsH1, "name": run["name"], "status": "completed"}
	job["conclusion"], job["started_at"], job["completed_at"] = run["conclusion"], run["started_at"], run["completed_at"]
	return job
}

// run is r's run id.
func (r bootReadsRerun) run(id int64) map[string]any {
	for attempt, ids := range r.ids {
		if i := slices.Index(ids, id); i >= 0 {
			return r.runs[attempt][i]
		}
	}
	return nil
}

// listingPath is the path and query of page 1 of r's newest attempt's runs.
func (r bootReadsRerun) listingPath() string {
	return fmt.Sprintf("%s/check-suites/%d/check-runs?filter=latest&per_page=100&page=1", bootReadsRepoPath, r.suite)
}

// owe sets what the fake answers of each object the repair owes: R1 completed failure, R2 completed
// success, S's missing run, and page 1 of S's and N's newest attempt.
func (s *bootReadsServer) owe() {
	base, h, g := s.base, bootReadsH1, s.github
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, bootReadsRunR1),
		bootReadsRunObject(h, bootReadsRunR1, bootReadsSuiteA, bootReadsWorkflowA, bootReadsNameR1, base.Add(time.Minute), base.Add(6*time.Minute), "failure"))
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, bootReadsRunR2),
		bootReadsRunObject(h, bootReadsRunR2, bootReadsSuiteU, bootReadsWorkflowU, bootReadsNameR2, base.Add(time.Minute), base.Add(3*time.Minute), "success"))
	g.set(fmt.Sprintf("%s/check-runs/%d", bootReadsRepoPath, s.short.withheld), s.short.run(s.short.withheld))
	for _, rerun := range []bootReadsRerun{s.short, s.unplaced} {
		g.set(rerun.listingPath(), map[string]any{"total_count": len(rerun.runs[1]), "check_runs": rerun.runs[1]})
	}
}

// bootReadsGitHubTime is at as GitHub writes a time.
func bootReadsGitHubTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// bootReadsActions is GitHub Actions as a run, a suite and a workflow run name their App.
func bootReadsActions() map[string]any {
	return map[string]any{"id": bootReadsActionsApp, "slug": "github-actions", "name": "GitHub Actions"}
}

// bootReadsRepository is the repository as a delivery names it.
func bootReadsRepository() map[string]any {
	return map[string]any{"id": bootReadsRepoID, "name": bootReadsName, "full_name": bootReadsRepo, "owner": map[string]any{"login": bootReadsOwner}, "default_branch": "main"}
}

// bootReadsRunObject is check run id of suite at head, named name, of GitHub Actions' workflow run
// workflowRun, started at startedAt: completed with conclusion at completedAt, or in progress where
// completedAt is zero.
func bootReadsRunObject(head string, id, suite, workflowRun int64, name string, startedAt, completedAt time.Time, conclusion string) map[string]any {
	run := map[string]any{"id": id, "name": name, "head_sha": head, "status": "in_progress", "conclusion": nil, "completed_at": nil}
	run["started_at"], run["external_id"] = bootReadsGitHubTime(startedAt), ""
	run["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", bootReadsRepo, workflowRun, id)
	run["app"], run["check_suite"] = bootReadsActions(), map[string]any{"id": suite}
	run["output"] = map[string]any{"title": name, "summary": "", "text": nil, "annotations_count": 0}
	if !completedAt.IsZero() {
		run["status"], run["conclusion"], run["completed_at"] = "completed", conclusion, bootReadsGitHubTime(completedAt)
	}
	return run
}

// bootReadsSuiteObject is GitHub Actions' check suite id at head of pull request number, completed
// with count runs and conclusion, created at createdAt and completed at updatedAt.
func bootReadsSuiteObject(head string, number int, id int64, count int, conclusion string, createdAt, updatedAt time.Time) map[string]any {
	suite := map[string]any{"id": id, "head_sha": head, "head_branch": "feature", "status": "completed", "conclusion": conclusion}
	suite["app"], suite["latest_check_runs_count"] = bootReadsActions(), count
	suite["created_at"], suite["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(updatedAt)
	suite["pull_requests"] = []any{map[string]any{"number": number}}
	return suite
}

// bootReadsWorkflowRunObject is attempt of workflow run id of suite at head, a pull_request run
// completed with conclusion, started at startedAt and updated at updatedAt.
func bootReadsWorkflowRunObject(head string, id, suite int64, attempt int, conclusion string, startedAt, updatedAt time.Time) map[string]any {
	run := map[string]any{"id": id, "name": "CI", "run_attempt": attempt, "check_suite_id": suite, "head_sha": head, "head_branch": "feature"}
	run["event"], run["path"], run["status"], run["conclusion"] = "pull_request", ".github/workflows/ci.yaml", "completed", conclusion
	run["run_started_at"], run["updated_at"] = bootReadsGitHubTime(startedAt), bootReadsGitHubTime(updatedAt)
	return run
}

// bootReadsTrustedSender is the sender of every status the run delivers: the App whose webhook alone
// the listener copies statuses from.
func bootReadsTrustedSender() map[string]any {
	return map[string]any{"login": "legion-ci[bot]", "id": 4242, "type": "Bot"}
}

// bootReadsCreator is a Bot creator of a listed status.
func bootReadsCreator(login string, id int64) map[string]any {
	return map[string]any{"login": login, "id": id, "type": "Bot"}
}

// bootReadsStatusBody is GitHub's status delivery of context at head in state, status id created at
// createdAt, sent by sender.
func bootReadsStatusBody(head, context, state string, id int64, createdAt time.Time, sender map[string]any) map[string]any {
	body := map[string]any{"id": id, "sha": head, "name": bootReadsRepo, "context": context, "state": state, "sender": sender}
	body["description"], body["target_url"] = state+" "+context, "https://ci.example/"+context
	body["created_at"], body["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	body["branches"], body["commit"], body["repository"] = []any{}, map[string]any{"sha": head}, bootReadsRepository()
	return body
}

// bootReadsListedStatus is a status as GitHub's status list gives it, of creator or none (nil).
func bootReadsListedStatus(id int64, context, state string, createdAt time.Time, creator map[string]any) map[string]any {
	status := map[string]any{"id": id, "context": context, "state": state, "creator": nil}
	status["created_at"], status["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	status["description"], status["target_url"] = state+" "+context, "https://ci.example/"+context
	if creator != nil {
		status["creator"] = creator
	}
	return status
}

// bootReadsRunIn is check run id of head, and whether head holds it.
func bootReadsRunIn(head cievents.Head, id int64) (cievidence.CheckRun, bool) {
	for _, run := range head.Runs {
		if run.ID == id {
			return run, true
		}
	}
	return cievidence.CheckRun{}, false
}

// bootReadsSuiteGaps are head's gaps of suite.
func bootReadsSuiteGaps(head cievents.Head, suite int64) []cievents.Gap {
	var gaps []cievents.Gap
	for _, gap := range head.Missing {
		if gap.SuiteID == suite {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

// bootReadsInstallationCalls is the server's count of calls under caller made with an installation's
// token: the App's own calls, its token mints among them, count under an installation of app-<id>.
func bootReadsInstallationCalls(samples []gitHubSample, caller string) float64 {
	var total float64
	for _, sample := range samples {
		if sample.name == "envoy_dispatch_github_requests_total" && sample.labels["caller"] == caller &&
			!strings.HasPrefix(sample.labels["installation"], "app-") {
			total += sample.value
		}
	}
	return total
}
