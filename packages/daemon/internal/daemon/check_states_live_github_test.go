//go:build e2e

package daemon

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	statesMakerApp        = "dispatch-app"
	statesMakerReconcile  = "ci-results-repair"
	statesMakerRepair     = "ci-repair"
	statesMakerBackfill   = "ci-backfill"
	statesMakerSettlement = "state-settlement"
	statesMakerIntake     = "dispatch-api-client"
	statesMakerDaemon     = "daemon"
	statesMakerNobody     = "unattributed"
)

const (
	statesRepairAgent   = "envoy-dispatch-ci-repair"
	statesBackfillAgent = "envoy-dispatch-ci-backfill"
)

const statesRateLimit = 5000

const statesInstallation = 1

const statesMintPrefix = "ghs_checkstates_"

var statesInstallationGrant = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read",
	"statuses": "read",
}

var statesCIResultsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/\.github(%2F|/)workflows(%2F|/)ci-results(-push)?\.yaml/runs$`)

// statesCIResultsWorkflow is the CI-results repair's read of a CI-results workflow's state, which it
// makes before it lists the workflow's runs: a 404 there reads the workflow as missing, and the
// repair lists nothing of it for an hour.
var statesCIResultsWorkflow = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/\.github(%2F|/)workflows(%2F|/)ci-results(-push)?\.yaml$`)

var statesCIEvidence = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(commits/[^/]+/(check-runs|check-suites|status|statuses)|statuses/[^/]+|check-runs/[^/]+|check-suites/[^/]+(/check-runs)?)$`)

var statesCommitRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/([^/]+)/(check-runs|check-suites|status|statuses)$`)

type statesGitHubRequest struct {
	at           time.Time
	method, path string
	query        string
	token, agent string
	asked        string
	status       int
}

type statesRun struct {
	id                       int64
	name, status, conclusion string
	startedAt, completedAt   time.Time
}

func (run statesRun) suiteID() int64 { return run.id + 1_000_000 }

func (run statesRun) workflowRunID() int64 { return run.id + 2_000_000 }

func (run statesRun) updatedAt() time.Time {
	if !run.completedAt.IsZero() {
		return run.completedAt
	}
	return run.startedAt
}

type statesPull struct {
	number      int
	repo        string
	head        string
	branch      string
	title       string
	body        string
	updatedAt   time.Time
	state       string
	merged      bool
	mergedAt    time.Time
	mergeCommit string
}

func (p statesPull) open() bool {
	return !p.merged && (p.state == "" || p.state == "open")
}

func statesClaim(key string) string {
	return "Dispatch: " + key
}

func (p statesPull) repository() string {
	if p.repo != "" {
		return p.repo
	}
	return liveRepo
}

type statesPullKey struct {
	repo   string
	number int
}

type statesGitHub struct {
	t   *testing.T
	url string

	mu       sync.Mutex
	logged   []statesGitHubRequest
	minted   int
	listings []time.Time
	runs     map[string][]statesRun
	pulls    map[statesPullKey]statesPull
	branches map[string]string
	window   *rankWindowGitHub
	land     *statesLandGitHub
}

func startStatesGitHub(t *testing.T) *statesGitHub {
	t.Helper()
	g := &statesGitHub{t: t, runs: map[string][]statesRun{}, pulls: map[statesPullKey]statesPull{},
		branches: map[string]string{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

func (g *statesGitHub) holds(head string, runs ...statesRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[head] = slices.Clone(runs)
}

func (g *statesGitHub) pull(pull statesPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[statesPullKey{repo: pull.repository(), number: pull.number}] = pull
	g.branches[pull.head] = pull.branch
}

func (g *statesGitHub) heldAt(head string) ([]statesRun, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs[head]), g.branches[head]
}

func (g *statesGitHub) heldRun(is func(statesRun) bool) (string, statesRun, string, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for head, runs := range g.runs {
		for _, run := range runs {
			if is(run) {
				return head, run, g.branches[head], true
			}
		}
	}
	return "", statesRun{}, "", false
}

func (g *statesGitHub) serve(w http.ResponseWriter, req *http.Request) {
	arrived := time.Now()
	body, _ := io.ReadAll(req.Body)
	token := statesCredential(req.Header.Get("Authorization"))
	agent := req.Header.Get("User-Agent")
	path := req.URL.EscapedPath()
	g.mu.Lock()
	maker := g.makerLocked(token, agent, path)
	g.mu.Unlock()
	var status int
	var answer any
	handled := false
	if g.land != nil && maker != statesMakerDaemon {
		status, answer, handled = g.land.answer(req, body)
	}
	windowRequest := g.window != nil && maker != statesMakerDaemon &&
		(path == "/graphql" || strings.HasPrefix(path, "/repos/acme/legion/") ||
			strings.HasPrefix(path, "/repos/acme/infra/") || path == "/repos/acme/legion" || path == "/repos/acme/infra") &&
		!strings.HasSuffix(path, "/installation") && !statesCIResultsListing.MatchString(path) && !statesCIResultsWorkflow.MatchString(path) &&
		!statesPullCIRead.MatchString(path)
	if !handled && windowRequest {
		recorder := httptest.NewRecorder()
		req.Body = io.NopCloser(bytes.NewReader(body))
		g.window.serve(recorder, req)
		status = recorder.Code
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			g.t.Errorf("decode window GitHub answer for %s %s: %v", req.Method, path, err)
		}
	} else if !handled {
		status, answer = g.answer(maker, token, req.Method, path, req.URL.Query(), body)
	}
	g.mu.Lock()
	g.logged = append(g.logged, statesGitHubRequest{at: arrived, method: req.Method, path: path, query: req.URL.RawQuery,
		token: token, agent: agent, asked: maker, status: status})
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("X-RateLimit-Limit", strconv.Itoa(statesRateLimit))
	w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(statesRateLimit-1))
	w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(arrived.Add(time.Hour).Unix(), 10))
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

func statesCredential(header string) string {
	for _, scheme := range []string{"Bearer ", "bearer ", "token ", "Token "} {
		if rest, ok := strings.CutPrefix(header, scheme); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

func statesIsJWT(token string) bool {
	parts := strings.Split(token, ".")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
}

func (g *statesGitHub) makerLocked(token, agent, path string) string {
	switch {
	case agent == statesRepairAgent:
		return statesMakerRepair
	case agent == statesBackfillAgent:
		return statesMakerBackfill
	case token == "":
		return statesMakerNobody
	case statesIsJWT(token):
		return statesMakerApp
	case strings.HasPrefix(token, workflowAppToken):
		return statesMakerDaemon
	case !strings.HasPrefix(token, statesMintPrefix):
		return statesMakerNobody
	case statesCIResultsListing.MatchString(path):
		g.listings = append(g.listings, time.Now())
		return statesMakerReconcile
	case statesCIEvidence.MatchString(path):
		return statesMakerSettlement
	}
	return statesMakerIntake
}

func (g *statesGitHub) awaitReconcileToken(since time.Time, within time.Duration) {
	g.t.Helper()
	if !testwait.Holds(within, 200*time.Millisecond, func() bool {
		g.mu.Lock()
		defer g.mu.Unlock()
		return slices.ContainsFunc(g.listings, func(at time.Time) bool { return !at.Before(since) })
	}) {
		g.t.Fatalf("the stand-in of GitHub saw no listing of the CI-results runs within %s, so no pass of Dispatch's CI-results repair has run: %s",
			within, g.summary(since))
	}
}

func (g *statesGitHub) since(from time.Time) []statesLoggedRequest {
	g.mu.Lock()
	logged := slices.Clone(g.logged)
	g.mu.Unlock()
	var out []statesLoggedRequest
	for _, request := range logged {
		if !request.at.Before(from) && request.path != "/rate_limit" {
			out = append(out, statesLoggedRequest{statesGitHubRequest: request, maker: request.asked})
		}
	}
	return out
}

type statesLoggedRequest struct {
	statesGitHubRequest
	maker string
}

func (r statesLoggedRequest) String() string {
	target := r.path
	if r.query != "" {
		target += "?" + r.query
	}
	return fmt.Sprintf("%s %s %s -> %d (%s)", r.at.UTC().Format("15:04:05.000"), r.method, target, r.status, r.maker)
}

func (g *statesGitHub) settlement(from time.Time) []statesLoggedRequest {
	return g.by(statesMakerSettlement, from)
}

func (g *statesGitHub) by(maker string, from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, request := range g.since(from) {
		if request.maker == maker {
			out = append(out, request)
		}
	}
	return out
}

func (g *statesGitHub) readsOf(head string, from time.Time) []statesLoggedRequest {
	held, _ := g.heldAt(head)
	objects := map[string]bool{}
	for _, run := range held {
		objects["check-runs/"+strconv.FormatInt(run.id, 10)] = true
		objects["check-suites/"+strconv.FormatInt(run.suiteID(), 10)] = true
		objects["actions/runs/"+strconv.FormatInt(run.workflowRunID(), 10)] = true
	}
	var out []statesLoggedRequest
	for _, request := range g.since(from) {
		object := ""
		if match := statesObjectRead.FindStringSubmatch(request.path); match != nil {
			object = match[1] + "/" + match[2]
		} else if match := statesWorkflowRunRead.FindStringSubmatch(request.path); match != nil {
			object = "actions/runs/" + match[1]
		}
		commit := statesCIEvidence.MatchString(request.path) && strings.Contains(request.path, head)
		listing := statesWorkflowRunsListing.MatchString(request.path) && strings.Contains(request.query, head)
		if commit || listing || objects[object] {
			out = append(out, request)
		}
	}
	return out
}

func (g *statesGitHub) summary(from time.Time) string {
	counts := map[string]int{}
	for _, request := range g.since(from) {
		counts[request.maker]++
	}
	if len(counts) == 0 {
		return "no request"
	}
	var parts []string
	for _, maker := range []string{statesMakerApp, statesMakerIntake, statesMakerReconcile, statesMakerRepair, statesMakerBackfill, statesMakerDaemon, statesMakerSettlement, statesMakerNobody} {
		if counts[maker] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", maker, counts[maker]))
		}
	}
	return strings.Join(parts, ", ")
}

func (g *statesGitHub) answer(maker, token, method, path string, query url.Values, body []byte) (int, any) {
	switch {
	case maker == statesMakerSettlement:
		return http.StatusInternalServerError, map[string]any{"message": "the check states proof's stand-in answers every read attributable to state settlement 500"}
	case statesIsJWT(token):
		return g.appAnswer(method, path, body)
	case maker == statesMakerReconcile, maker == statesMakerRepair, maker == statesMakerBackfill, maker == statesMakerIntake:
		return g.installationAnswer(method, path, query)
	case maker == statesMakerDaemon:
		return g.daemonAnswer(method, path)
	}
	return http.StatusUnauthorized, map[string]any{"message": "Bad credentials"}
}

func (g *statesGitHub) appAnswer(method, path string, body []byte) (int, any) {
	grant := statesInstallationGrant
	if g.window != nil {
		grant = make(map[string]string, len(statesInstallationGrant))
		for key, value := range statesInstallationGrant {
			grant[key] = value
		}
		grant["checks"] = "write"
	}
	installation := map[string]any{"id": statesInstallation, "app_id": 1, "app_slug": "check-states-proof",
		"account": map[string]any{"login": "acme"}, "permissions": grant}
	switch {
	case method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation"):
		return http.StatusOK, installation
	case method == http.MethodGet && path == "/app/installations/"+strconv.Itoa(statesInstallation):
		return http.StatusOK, installation
	case method == http.MethodGet && path == "/app/installations":
		return http.StatusOK, []any{installation}
	case method == http.MethodPost && path == "/app/installations/"+strconv.Itoa(statesInstallation)+"/access_tokens":
		var asked struct {
			Permissions   map[string]string `json:"permissions"`
			Repositories  []string          `json:"repositories"`
			RepositoryIDs []int             `json:"repository_ids"`
		}
		_ = json.Unmarshal(body, &asked)
		g.mu.Lock()
		g.minted++
		token := statesMintPrefix + strconv.Itoa(g.minted)
		g.mu.Unlock()
		answer := map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": asked.Permissions}
		if (len(asked.RepositoryIDs) != 0 || len(asked.Repositories) != 0) && g.window != nil {
			repositories := []map[string]any{}
			for _, repo := range append([]*rankWindowGitHub{g.window}, g.window.others...) {
				_, name, _ := strings.Cut(repo.repo, "/")
				if slices.Contains(asked.RepositoryIDs, repo.repoID) || slices.Contains(asked.Repositories, name) {
					repositories = append(repositories, map[string]any{"id": repo.repoID, "full_name": repo.repo})
				}
			}
			answer["repositories"] = repositories
			answer["repository_selection"] = "selected"
		}
		return http.StatusCreated, answer
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

var statesObjectRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(check-runs|check-suites)/([0-9]+)(/check-runs)?$`)

var statesWorkflowRunRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs/([0-9]+)(/attempts/([0-9]+))?$`)

var statesWorkflowRunsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs$`)

// statesPullCIRead is the merge bot's read of a pull request's own ci: the pull_request runs of
// ci.yaml at a head, and the jobs of a run's first attempt. Without an answer the bot reads a
// holder's own ci as unread, and the window holds no pull request behind it.
var statesPullCIRead = regexp.MustCompile(`^/repos/(acme/legion|acme/infra)/actions/(?:workflows/ci\.yaml/runs|runs/([0-9]+)/attempts/1/jobs)$`)

func (g *statesGitHub) installationAnswer(method, path string, query url.Values) (int, any) {
	if method != http.MethodGet {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	if path == "/installation/repositories" {
		repos := []any{statesRepository(liveRepo)}
		if g.window != nil {
			repos = append(repos, statesRepository("acme/legion"), statesRepository("acme/infra"))
		}
		return http.StatusOK, map[string]any{"total_count": len(repos), "repositories": repos}
	}
	if path == "/rate_limit" {
		core := map[string]any{"limit": statesRateLimit, "remaining": statesRateLimit - 1, "used": 1,
			"reset": time.Now().Add(time.Hour).Unix()}
		return http.StatusOK, map[string]any{"resources": map[string]any{"core": core}, "rate": core}
	}
	if statesCIResultsListing.MatchString(path) {
		return http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}}
	}
	if statesCIResultsWorkflow.MatchString(path) {
		return http.StatusOK, map[string]any{"state": "active"}
	}
	if match := statesPullCIRead.FindStringSubmatch(path); match != nil {
		if match[2] == "" {
			return g.pullRunsAnswer(match[1], query)
		}
		return g.runJobsAnswer(match[1], match[2])
	}
	later := query.Get("page") != "" && query.Get("page") != "1"
	if match := statesCommitRead.FindStringSubmatch(path); match != nil {
		head := match[2]
		held, branch := g.heldAt(head)
		if later {
			held = nil
		}
		switch match[3] {
		case "check-runs":
			runs := make([]any, 0, len(held))
			for _, run := range held {
				runs = append(runs, statesRunObject(head, run))
			}
			return http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs}
		case "check-suites":
			suites := make([]any, 0, len(held))
			for _, run := range held {
				suites = append(suites, statesSuiteObject(head, branch, run))
			}
			return http.StatusOK, map[string]any{"total_count": len(suites), "check_suites": suites}
		case "status":
			return http.StatusOK, map[string]any{"state": "pending", "statuses": []any{}, "total_count": 0}
		default:
			return http.StatusOK, []any{}
		}
	}
	if statesWorkflowRunsListing.MatchString(path) && query.Get("head_sha") != "" {
		head := query.Get("head_sha")
		held, branch := g.heldAt(head)
		if later {
			held = nil
		}
		runs := make([]any, 0, len(held))
		for _, run := range held {
			runs = append(runs, statesWorkflowRunObject(head, branch, run))
		}
		return http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs}
	}
	if match := statesObjectRead.FindStringSubmatch(path); match != nil {
		id, _ := strconv.ParseInt(match[2], 10, 64)
		head, run, branch, held := g.heldRun(func(run statesRun) bool {
			return match[1] == "check-runs" && run.id == id || match[1] == "check-suites" && run.suiteID() == id
		})
		switch {
		case !held || match[1] == "check-runs" && match[3] != "":
		case match[1] == "check-runs":
			return http.StatusOK, statesRunObject(head, run)
		case match[3] == "":
			return http.StatusOK, statesSuiteObject(head, branch, run)
		case later:
			return http.StatusOK, map[string]any{"total_count": 1, "check_runs": []any{}}
		default:
			return http.StatusOK, map[string]any{"total_count": 1, "check_runs": []any{statesRunObject(head, run)}}
		}
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	if match := statesWorkflowRunRead.FindStringSubmatch(path); match != nil {
		id, _ := strconv.ParseInt(match[1], 10, 64)
		head, run, branch, held := g.heldRun(func(run statesRun) bool { return run.workflowRunID() == id })
		if held && (match[3] == "" || match[3] == "1") {
			return http.StatusOK, statesWorkflowRunObject(head, branch, run)
		}
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	if path == "/repos/"+liveRepo {
		return http.StatusOK, statesRepository(liveRepo)
	}
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo+"/pulls/")
	if ours {
		number, tail, _ := strings.Cut(rest, "/")
		n, err := strconv.Atoi(number)
		g.mu.Lock()
		pull, held := g.pulls[statesPullKey{repo: liveRepo, number: n}]
		g.mu.Unlock()
		switch {
		case err != nil || !held:
		case tail == "":
			return http.StatusOK, statesPullObject(pull)
		case tail == "commits" || tail == "files" || tail == "reviews":
			return http.StatusOK, []any{}
		}
	}
	if strings.HasPrefix(path, "/repos/"+liveRepo+"/commits/") && strings.HasSuffix(path, "/pulls") {
		return http.StatusOK, []any{}
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

func (g *statesGitHub) pullAt(repo, head string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	for at, pull := range g.pulls {
		if at.repo == repo && pull.head == head {
			return true
		}
	}
	return false
}

func (g *statesGitHub) pullRunsAnswer(repo string, query url.Values) (int, any) {
	head := query.Get("head_sha")
	held, branch := g.heldAt(head)
	if query.Get("event") != "pull_request" || !g.pullAt(repo, head) {
		held = nil
	}
	runs := []any{}
	for _, run := range held {
		object := statesWorkflowRunObject(head, branch, run)
		object["created_at"] = object["run_started_at"]
		object["html_url"] = fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.workflowRunID())
		object["repository"] = statesRepository(repo)
		runs = append(runs, object)
	}
	return http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs}
}

func (g *statesGitHub) runJobsAnswer(repo, runID string) (int, any) {
	id, _ := strconv.ParseInt(runID, 10, 64)
	head, run, _, held := g.heldRun(func(run statesRun) bool { return run.workflowRunID() == id })
	if !held || !g.pullAt(repo, head) {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	return http.StatusOK, map[string]any{"total_count": 1, "jobs": []any{map[string]any{
		"id": run.id, "run_id": id, "run_attempt": 1, "name": run.name, "head_sha": head, "status": run.status, "conclusion": run.conclusion,
		"check_run_url": fmt.Sprintf("%s/repos/%s/check-runs/%d", g.url, repo, run.id),
		"steps":         []any{map[string]any{"name": "Build and test", "status": run.status, "conclusion": run.conclusion}},
	}}}
}

func (g *statesGitHub) daemonAnswer(method, path string) (int, any) {
	if method == http.MethodPost && path == "/graphql" {
		return http.StatusOK, map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequest": nil}}}
	}
	if method != http.MethodGet {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	rest, isRepository := strings.CutPrefix(path, "/repos/")
	parts := strings.Split(rest, "/")
	switch {
	case isRepository && len(parts) == 2:
		return http.StatusOK, map[string]any{"full_name": parts[0] + "/" + parts[1], "default_branch": "main"}
	case isRepository && len(parts) == 6 && strings.Join(parts[2:], "/") == "git/ref/heads/main":
		if g.window != nil {
			repo := parts[0] + "/" + parts[1]
			for _, window := range append([]*rankWindowGitHub{g.window}, g.window.others...) {
				if window.repo == repo {
					window.mu.Lock()
					head := window.base
					window.mu.Unlock()
					return http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": head}}
				}
			}
		}
	case isRepository && len(parts) == 3 && parts[2] == "pulls":
		g.mu.Lock()
		var listed []any
		for _, pull := range g.pulls {
			if pull.repository() == parts[0]+"/"+parts[1] && pull.open() {
				listed = append(listed, statesPullObject(pull))
			}
		}
		g.mu.Unlock()
		return http.StatusOK, listed
	case isRepository && len(parts) >= 4 && parts[2] == "pulls":
		n, err := strconv.Atoi(parts[3])
		g.mu.Lock()
		pull, held := g.pulls[statesPullKey{repo: parts[0] + "/" + parts[1], number: n}]
		g.mu.Unlock()
		switch {
		case err != nil || !held:
		case len(parts) == 4:
			return http.StatusOK, statesPullObject(pull)
		case len(parts) == 5 && parts[4] == "reviews":
			return http.StatusOK, []any{}
		}
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

func (r *statesProof) checkStandInPullLifecycle() {
	g := startStatesGitHub(r.t)
	g.pull(statesPull{number: 1})
	g.pull(statesPull{number: 2, merged: true})
	path := "/repos/" + liveRepo + "/pulls"
	status, body := g.daemonAnswer(http.MethodGet, path)
	if status != http.StatusOK {
		r.fail("github-open-list", "list pull requests: status %d, body %v", status, body)
	}
	listed := body.([]any)
	if len(listed) != 1 || listed[0].(map[string]any)["number"] != 1 {
		r.fail("github-open-list", "open list = %v, want only #1", listed)
	}
	status, body = g.daemonAnswer(http.MethodGet, path+"/2")
	if status != http.StatusOK || body.(map[string]any)["state"] != "closed" {
		r.fail("github-merged-pull-state", "read merged pull request: status %d, body %v, want closed #2", status, body)
	}
	r.note("GitHub's stand-in lists open #1 alone and reports merged #2 as closed")
}

const statesRepositoryID = 4242

func statesRepository(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{"id": statesRepositoryID, "full_name": full, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
}

func statesPullObject(pull statesPull) map[string]any {
	repo := pull.repository()
	state := "closed"
	if pull.open() {
		state = "open"
	}
	object := map[string]any{
		"number": pull.number, "state": state, "title": pull.title, "body": pull.body,
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", repo, pull.number),
		"updated_at": pull.updatedAt.UTC().Format(time.RFC3339),
		"mergeable":  true, "mergeable_state": "clean", "merged": pull.merged, "draft": false,
		"user": map[string]any{"login": "check-states-author"},
		"base": map[string]any{"ref": "main", "repo": statesRepository(repo)},
		"head": map[string]any{"ref": pull.branch, "sha": pull.head, "repo": statesRepository(repo)},
	}
	if state == "closed" {
		object["closed_at"] = pull.updatedAt.UTC().Format(time.RFC3339)
	}
	if pull.merged {
		mergeCommit := pull.mergeCommit
		if mergeCommit == "" {
			mergeCommit = headCommit(pull.head, "merge")
		}
		object["merged_at"] = pull.mergedAt.UTC().Format(time.RFC3339)
		object["merge_commit_sha"] = mergeCommit
		object["merged_by"] = map[string]any{"login": "check-states-author"}
	}
	return object
}

func statesRunObject(head string, run statesRun) map[string]any {
	page := fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", liveRepo, run.workflowRunID(), run.id)
	object := map[string]any{
		"id": run.id, "name": run.name, "head_sha": head, "status": run.status,
		"html_url": page, "details_url": page,
		"started_at":  run.startedAt.UTC().Format(time.RFC3339),
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": run.suiteID()},
	}
	if run.conclusion != "" {
		object["conclusion"] = run.conclusion
	} else {
		object["conclusion"] = nil
	}
	if !run.completedAt.IsZero() {
		object["completed_at"] = run.completedAt.UTC().Format(time.RFC3339)
	} else {
		object["completed_at"] = nil
	}
	return object
}

const statesWorkflowPath = ".github/workflows/ci.yaml"

func statesSuiteObject(head, branch string, run statesRun) map[string]any {
	object := map[string]any{
		"id": run.suiteID(), "head_sha": head, "head_branch": branch, "status": run.status, "conclusion": nil,
		"latest_check_runs_count": 1, "app": map[string]any{"id": 15368, "slug": "github-actions"},
		"created_at": run.startedAt.UTC().Format(time.RFC3339), "updated_at": run.updatedAt().UTC().Format(time.RFC3339), "pull_requests": []any{},
		"repository": statesRepository(liveRepo),
	}
	if run.conclusion != "" {
		object["conclusion"] = run.conclusion
	}
	return object
}

func statesWorkflowRunObject(head, branch string, run statesRun) map[string]any {
	object := map[string]any{
		"id": run.workflowRunID(), "run_attempt": 1, "check_suite_id": run.suiteID(), "head_sha": head, "head_branch": branch,
		"path": statesWorkflowPath, "event": "pull_request", "status": run.status, "conclusion": nil,
		"run_started_at": run.startedAt.UTC().Format(time.RFC3339), "updated_at": run.updatedAt().UTC().Format(time.RFC3339),
		"html_url":      fmt.Sprintf("https://github.com/%s/actions/runs/%d", liveRepo, run.workflowRunID()),
		"pull_requests": []any{}, "repository": statesRepository(liveRepo),
	}
	if run.conclusion != "" {
		object["conclusion"] = run.conclusion
	}
	return object
}

func statesPullRefs(pull statesPull, head string) []any {
	return []any{map[string]any{
		"number": pull.number,
		"head":   map[string]any{"ref": pull.branch, "sha": head},
		"base":   map[string]any{"ref": "main"},
	}}
}

func checkSuiteHook(pull statesPull, head string, run statesRun) map[string]any {
	suite := statesSuiteObject(head, pull.branch, run)
	suite["pull_requests"] = statesPullRefs(pull, head)
	return map[string]any{
		"action": "completed", "check_suite": suite, "repository": statesRepositoryHook(),
		"sender": map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func workflowRunHook(pull statesPull, head string, run statesRun) map[string]any {
	workflowRun := statesWorkflowRunObject(head, pull.branch, run)
	workflowRun["pull_requests"] = statesPullRefs(pull, head)
	return map[string]any{
		"action": "completed", "workflow_run": workflowRun, "repository": statesRepositoryHook(),
		"sender": map[string]any{"login": "check-states-author", "type": "User"},
	}
}
