//go:build e2e

package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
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

const bootReadsOwner = "cybermonklabs"
const bootReadsName = "legion"
const bootReadsRepo = bootReadsOwner + "/" + bootReadsName
const bootReadsRepoPath = "/repos/" + bootReadsRepo
const bootReadsRepoID = 650001
const bootReadsInstallation = 79
const bootReadsOtherRepo = "example/deployment"
const bootReadsOtherRepoID = 650002
const bootReadsOtherInstallation = 80

const bootReadsAppID = 5341305

const bootReadsActionsApp = 15368

const bootReadsProject = "LGN"

const bootReadsBaseSHA = "0123456789abcdef0123456789abcdef01234567"

var bootReadsH1 = strings.Repeat("a1", 20)
var bootReadsH2 = strings.Repeat("b2", 20)
var bootReadsH3 = strings.Repeat("c3", 20)

const bootReadsMarked = "ci/marked"
const bootReadsGapped = "ci/gapped"
const bootReadsRequired = "ci/required"

const bootReadsRequiredID = 9301

var bootReadsMergeGroupHead = strings.Repeat("e5", 20)

const bootReadsMergeGrouped = "ci/merge-group"

type bootReadsContext struct {
	head, name string
}

var bootReadsMarkedAtH1 = bootReadsContext{bootReadsH1, bootReadsMarked}
var bootReadsGappedAtH1 = bootReadsContext{bootReadsH1, bootReadsGapped}
var bootReadsRequiredAtH3 = bootReadsContext{bootReadsH3, bootReadsRequired}
var bootReadsMergeGroupedAtM = bootReadsContext{bootReadsMergeGroupHead, bootReadsMergeGrouped}

var bootReadsScheduledHead = strings.Repeat("f6", 20)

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
const bootReadsSuiteScheduled int64 = 61007
const bootReadsWorkflowScheduled int64 = 62007
const bootReadsBaseS int64 = 71_000_000
const bootReadsBaseP int64 = 73_000_000
const bootReadsBaseN int64 = 75_000_000

const bootReadsSuiteZ int64 = 61000
const bootReadsWorkflowZ int64 = 62000
const bootReadsRunR0 int64 = 63000

const bootReadsNameR1 = "build"
const bootReadsNameR2 = "unit"
const bootReadsNameR3 = "docs"
const bootReadsNameW2 = "docs-links"

var bootReadsSecondAttempt = time.Date(2026, 12, 18, 22, 40, 0, 0, time.UTC)

var bootReadsRecordedEpoch = time.Date(2026, 12, 18, 21, 0, 0, 0, time.UTC)

type bootReadsPull struct {
	number   int
	head     string
	branch   string
	issue    string
	title    string
	eventAgo time.Duration
	approved bool
}

var bootReadsPulls = []bootReadsPull{
	{number: 101, head: bootReadsH1, branch: "feature-h1", issue: "LGN-1", title: "The head the lane reaches", eventAgo: 11 * time.Minute},
	{number: 102, head: bootReadsH2, branch: "feature-h2", issue: "LGN-2", title: "The head nothing reaches"},
	{number: 103, head: bootReadsH3, branch: "feature-h3", issue: "LGN-3", title: "The approved head whose required status is old", approved: true},
}

type bootReadsAnswer struct {
	status int
	body   string
}

func (a bootReadsAnswer) write(w http.ResponseWriter) {
	w.WriteHeader(a.status)
	_, _ = w.Write([]byte(a.body))
}

type bootReadsGitHub struct {
	t             *testing.T
	counter       *githubtest.Counter
	held          map[bootReadsContext]chan bootReadsAnswer
	mu            sync.Mutex
	answers       map[string]bootReadsAnswer
	statusQueries []bootReadsStatusQuery
	queries       []string
	created       map[int64]map[string]any
	nextRun       int64
	suitesOf      func(sha string) []any
}

func newBootReadsGitHub(t *testing.T) *bootReadsGitHub {
	g := &bootReadsGitHub{t: t, held: map[bootReadsContext]chan bootReadsAnswer{}, answers: map[string]bootReadsAnswer{}, created: map[int64]map[string]any{},
		nextRun: 990_000_001}
	for _, at := range []bootReadsContext{bootReadsMarkedAtH1, bootReadsGappedAtH1, bootReadsRequiredAtH3} {
		g.held[at] = make(chan bootReadsAnswer, 1)
	}
	g.counter = githubtest.NewCounter(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *bootReadsGitHub) set(path string, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		g.t.Fatalf("encode the answer of %s: %v", path, err)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answers[path] = bootReadsAnswer{status: http.StatusOK, body: string(body)}
}

func (g *bootReadsGitHub) answerStatus(at bootReadsContext, status int, value any) {
	g.t.Helper()
	g.held[at] <- bootReadsAnswer{status: status, body: bootReadsJSON(g.t, value)}
}

type bootReadsStatusQuery struct {
	bootReadsContext
	userAgent string
}

func (g *bootReadsGitHub) statusContextQueries() []bootReadsStatusQuery {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.statusQueries)
}

func (g *bootReadsGitHub) statusContext(w http.ResponseWriter, r *http.Request, variables map[string]any) {
	oid, _ := variables["oid"].(string)
	name, _ := variables["context"].(string)
	at := bootReadsContext{oid, name}
	g.mu.Lock()
	g.statusQueries = append(g.statusQueries, bootReadsStatusQuery{bootReadsContext: at, userAgent: r.UserAgent()})
	g.mu.Unlock()
	held, answered := g.held[at]
	if !answered {
		bootReadsWrite(w, http.StatusOK, bootReadsStatusContextAnswer(name, "", time.Time{}, nil))
		return
	}
	select {
	case answer := <-held:
		answer.write(w)
	case <-r.Context().Done():
	}
}

func bootReadsStatusContextAnswer(name, state string, createdAt time.Time, creator map[string]any) map[string]any {
	var found any
	if state != "" {
		found = map[string]any{"context": name, "state": strings.ToUpper(state), "description": state + " " + name,
			"targetUrl": "https://ci.example/" + name, "createdAt": bootReadsGitHubTime(createdAt), "creator": creator}
	}
	return map[string]any{"data": map[string]any{"repository": map[string]any{"object": map[string]any{"status": map[string]any{"context": found}}}}}
}

func bootReadsJSON(t *testing.T, value any) string {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode an answer: %v", err)
	}
	return string(body)
}

func bootReadsQuestion(r githubtest.Request) bool {
	return r.Kind == githubtest.GraphQLCheckSuites && r.UserAgent == ciRepairUserAgent
}

var (
	bootReadsAskedCommit     = regexp.MustCompile(`(h\d+):object\(oid:\$(h\d+)\)`)
	bootReadsAskedRepository = regexp.MustCompile(`(r\d+):repository\(`)
)

func (g *bootReadsGitHub) suitesOfCommits(w http.ResponseWriter, query string, variables map[string]any) {
	commits := map[string]any{}
	for _, asked := range bootReadsAskedCommit.FindAllStringSubmatch(query, -1) {
		sha, _ := variables[asked[2]].(string)
		commits[asked[1]] = map[string]any{"checkSuites": map[string]any{"nodes": g.suitesOf(sha), "pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}}}
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1}}
	for _, repository := range bootReadsAskedRepository.FindAllStringSubmatch(query, -1) {
		data[repository[1]] = commits
	}
	bootReadsWrite(w, http.StatusOK, map[string]any{"data": data})
}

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

func (g *bootReadsGitHub) ownCheckWrite(r githubtest.Request) bool {
	_, rest, ok := bootReadsSplitRepoPath(r.Path)
	if !ok || r.UserAgent == ciRepairUserAgent {
		return false
	}
	if r.Method == http.MethodPost {
		return rest == "/check-runs"
	}
	id, one := strings.CutPrefix(rest, "/check-runs/")
	n, err := strconv.ParseInt(id, 10, 64)
	g.mu.Lock()
	defer g.mu.Unlock()
	_, made := g.created[n]
	return r.Method == http.MethodPatch && one && err == nil && made
}

func (g *bootReadsGitHub) madeRuns() map[string]bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	own := map[string]bool{}
	for _, run := range g.created {
		name, _ := run["name"].(string)
		own[fmt.Sprintf("%q at %v", name, run["head_sha"])] = mergewindow.IsMergeOutputCheck(name)
	}
	return own
}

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
		return mergewindow.IsMergeOutputCheck(query.Get("check_name"))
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
		rules := []any{}
		if repo == bootReadsRepo {
			rules = append(rules, map[string]any{"type": "required_status_checks", "parameters": map[string]any{
				"required_status_checks": []any{map[string]any{"context": bootReadsRequired}}}})
		}
		bootReadsWrite(w, http.StatusOK, rules)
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

func (g *bootReadsGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	if r.UserAgent() == ciRepairUserAgent && strings.Contains(body.Query, "checkSuites(") {
		g.suitesOfCommits(w, body.Query, body.Variables)
		return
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

func bootReadsPullNode(pull bootReadsPull, repo, query string) map[string]any {
	node := map[string]any{"number": pull.number, "state": "OPEN", "headRefOid": pull.head, "headRefName": pull.branch, "baseRefName": "main"}
	node["isCrossRepository"], node["isDraft"], node["isInMergeQueue"], node["stack"] = false, false, false, nil
	node["title"], node["labels"] = pull.issue+": "+pull.title, map[string]any{"nodes": []any{}}
	if strings.Contains(query, "latestOpinionatedReviews(") {
		reviews := []any{}
		if pull.approved {
			reviews = append(reviews, map[string]any{"databaseId": 700 + pull.number, "state": "APPROVED", "author": map[string]any{"login": "alice"},
				"submittedAt": bootReadsGitHubTime(time.Now().Add(-time.Hour)), "commit": map[string]any{"oid": pull.head}})
		}
		node["latestOpinionatedReviews"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": reviews}
	}
	if strings.Contains(query, "approvalCheck:") {
		suites := map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}
		node["approvalCheck"] = map[string]any{"nodes": []any{map[string]any{"commit": map[string]any{"oid": pull.head, "checkSuites": suites}}}}
	}
	_ = repo
	return node
}

type bootReadsRecorded struct {
	suite       map[string]any
	latest, all []map[string]any
}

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

func bootReadsRenumber(t *testing.T, base, id int64) int64 {
	t.Helper()
	if id <= 1_000_000 || id >= 2_000_000 {
		t.Fatalf("the recorded id %d is outside the scrub's numbering", id)
	}
	return base + id - 1_000_000
}

type bootReadsRerun struct {
	name               string
	suite, workflowRun int64
	runs               [2][]map[string]any
	ids                [2][]int64
	started, updated   [2]time.Time
	completed          time.Time
	count              int
	conclusion         string
	withheld           int64
	jobs               bool
}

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

func bootReadsRecordedIDs(t *testing.T, runs []map[string]any) []int64 {
	t.Helper()
	ids := make([]int64, len(runs))
	for i, run := range runs {
		ids[i] = bootReadsNumber(t, run["id"])
	}
	return ids
}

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

func (r bootReadsRerun) rewrite(run map[string]any, id int64) map[string]any {
	out := maps.Clone(run)
	out["id"], out["head_sha"], out["app"] = id, bootReadsH1, bootReadsActions()
	out["check_suite"] = map[string]any{"id": r.suite}
	out["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", bootReadsRepo, r.workflowRun, id)
	out["details_url"] = out["html_url"]
	out["url"] = fmt.Sprintf("https://api.github.com%s/check-runs/%d", bootReadsRepoPath, id)
	return out
}

func (r bootReadsRerun) workflowRunObject(attempt int) map[string]any {
	conclusion := "failure"
	if attempt == 2 {
		conclusion = r.conclusion
	}
	return bootReadsWorkflowRunObject(bootReadsH1, r.workflowRun, r.suite, attempt, conclusion, r.started[attempt-1], r.updated[attempt-1])
}

func (r bootReadsRerun) suiteObject() map[string]any {
	return bootReadsSuiteObject(bootReadsH1, bootReadsPulls[0].number, r.suite, r.count, r.conclusion, r.started[0], r.completed)
}

func (r bootReadsRerun) job(run map[string]any, id int64) map[string]any {
	job := map[string]any{"id": id, "run_id": r.workflowRun, "run_attempt": 2, "head_sha": bootReadsH1, "name": run["name"], "status": "completed"}
	job["conclusion"], job["started_at"], job["completed_at"] = run["conclusion"], run["started_at"], run["completed_at"]
	return job
}

func (r bootReadsRerun) run(id int64) map[string]any {
	for attempt, ids := range r.ids {
		if i := slices.Index(ids, id); i >= 0 {
			return r.runs[attempt][i]
		}
	}
	return nil
}

func (r bootReadsRerun) listingPath() string {
	return fmt.Sprintf("%s/check-suites/%d/check-runs?filter=latest&page=1&per_page=100", bootReadsRepoPath, r.suite)
}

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

func bootReadsGitHubTime(at time.Time) string { return at.UTC().Format(time.RFC3339) }

func bootReadsActions() map[string]any {
	return map[string]any{"id": bootReadsActionsApp, "slug": "github-actions", "name": "GitHub Actions"}
}

func bootReadsRepository() map[string]any {
	return map[string]any{"id": bootReadsRepoID, "name": bootReadsName, "full_name": bootReadsRepo, "owner": map[string]any{"login": bootReadsOwner}, "default_branch": "main"}
}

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

func bootReadsSuiteObject(head string, number int, id int64, count int, conclusion string, createdAt, updatedAt time.Time) map[string]any {
	suite := map[string]any{"id": id, "head_sha": head, "head_branch": "feature", "status": "completed", "conclusion": conclusion}
	suite["app"], suite["latest_check_runs_count"] = bootReadsActions(), count
	suite["created_at"], suite["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(updatedAt)
	suite["pull_requests"] = []any{map[string]any{"number": number}}
	return suite
}

func bootReadsWorkflowRunObject(head string, id, suite int64, attempt int, conclusion string, startedAt, updatedAt time.Time) map[string]any {
	run := map[string]any{"id": id, "name": "CI", "run_attempt": attempt, "check_suite_id": suite, "head_sha": head, "head_branch": "feature"}
	run["event"], run["path"], run["status"], run["conclusion"] = "pull_request", ".github/workflows/ci.yaml", "completed", conclusion
	run["run_started_at"], run["updated_at"] = bootReadsGitHubTime(startedAt), bootReadsGitHubTime(updatedAt)
	return run
}

func bootReadsTrustedSender() map[string]any {
	return map[string]any{"login": "legion-ci[bot]", "id": 4242, "type": "Bot"}
}

func bootReadsCreator(login string, id int64) map[string]any {
	return map[string]any{"login": login, "id": id, "type": "Bot"}
}

func bootReadsStatusBody(head, context, state string, id int64, createdAt time.Time, sender map[string]any) map[string]any {
	body := map[string]any{"id": id, "sha": head, "name": bootReadsRepo, "context": context, "state": state, "sender": sender}
	body["description"], body["target_url"] = state+" "+context, "https://ci.example/"+context
	body["created_at"], body["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	body["branches"], body["commit"], body["repository"] = []any{}, map[string]any{"sha": head}, bootReadsRepository()
	return body
}

func bootReadsListedStatus(id int64, context, state string, createdAt time.Time, creator map[string]any) map[string]any {
	status := map[string]any{"id": id, "context": context, "state": state, "creator": nil}
	status["created_at"], status["updated_at"] = bootReadsGitHubTime(createdAt), bootReadsGitHubTime(createdAt)
	status["description"], status["target_url"] = state+" "+context, "https://ci.example/"+context
	if creator != nil {
		status["creator"] = creator
	}
	return status
}

func bootReadsRunIn(head cievents.Head, id int64) (cievidence.CheckRun, bool) {
	for _, run := range head.Runs {
		if run.ID == id {
			return run, true
		}
	}
	return cievidence.CheckRun{}, false
}

func bootReadsSuiteGaps(head cievents.Head, suite int64) []cievents.Gap {
	var gaps []cievents.Gap
	for _, gap := range head.Missing {
		if gap.SuiteID == suite {
			gaps = append(gaps, gap)
		}
	}
	return gaps
}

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
