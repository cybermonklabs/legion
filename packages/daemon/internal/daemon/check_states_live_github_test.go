//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// The stand-in of GitHub's REST API that every process of the check states proof calls: the run's
// Dispatch, through the GitHub App the run gives it (DISPATCH_GITHUB_API_BASE), and the daemon,
// through the workflow's App tokens (overrides.githubAPI). The listener is given no GitHub API at
// all and calls none. It is githubtest's fake, whose switch below is the proof's own.
//
// The stand-in logs each request it is sent, with when, what was asked, how it answered and what
// made it, and a case reads that log (statesGitHub.since). What made a request is read off the
// credential it carries, the one part of a request each of these clients sets apart:
//
//   - an App JWT (`Bearer <header>.<claims>.<signature>`): Dispatch's App itself, looking up an
//     installation or minting an installation token, which every client of Dispatch does before
//     it reads;
//   - the daemon's workflow token (workflowAppToken, workflowTokenRecorder's lease): the daemon's
//     own reads;
//   - an installation token the stand-in minted. Dispatch has two clients of the App, each minting
//     and keeping its own token (cmd/dispatch: the API's, which the delivery intakes and the API
//     routes share and which is the only GitHub client a part of the server's API, the check
//     states settler among them, can reach; and the CI reconcile pass's own, ciReconciler). Each
//     mint answers a token of its own, and a token is the CI reconcile pass's once the stand-in
//     has seen it list the runs of the CI-results workflows (contracts.CIResultsPath and
//     CIResultsPushPath), which that pass alone lists, after its heads, in every pass
//     (cireconcile's readCIResultsRuns). The rig waits for that listing before any case drives a
//     head (awaitReconcileToken), so every read of a head the pass makes carries a token the
//     stand-in already knows as the pass's. Every other minted token is the API client's.
//
// A request of the API client's token that reads a commit's CI evidence -- its check runs, its
// check suites or its commit statuses, or one check run -- is attributable to state settlement,
// since no other part of the server reads them with that client: the results route's read of a
// check's runs (api's readCIRuns) is the one other, and no case reads that route. The stand-in
// answers each such request 500 and logs it as state settlement's. So a settler that read GitHub
// for its states, as deriveCIResults reads the check runs at main, would read GitHub's 500 and
// leave its line in the log, which every case reads. The API client's other reads (a pull
// request, its commits, the installation's repositories) are logged as the delivery intake's and
// answered.
//
// What GitHub holds of each head the case tells the stand-in (holds): the check runs it answers a
// read of that head's check runs with, and the workflow run of each, which it answers a listing of
// that head's workflow runs with (statesWorkflowRunObject). Every other head holds none.

// The makers a request of the stand-in's log is attributed to.
const (
	statesMakerApp        = "dispatch-app"
	statesMakerReconcile  = "ci-reconcile"
	statesMakerSettlement = "state-settlement"
	statesMakerIntake     = "dispatch-api-client"
	statesMakerDaemon     = "daemon"
	statesMakerNobody     = "unattributed"
)

// statesInstallation is the one installation of the run's App, on every repository.
const statesInstallation = 1

// statesMintPrefix opens each installation token the stand-in mints.
const statesMintPrefix = "ghs_checkstates_"

// statesInstallationGrant is what the installation grants the App: every read Dispatch asks for but
// the commit statuses, so a read of a head is of its check runs and its check suites alone.
var statesInstallationGrant = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read",
}

// statesCIResultsListing is the listing of a CI-results workflow's runs, which only the CI reconcile
// pass sends: `/repos/{owner}/{repo}/actions/workflows/<.github/workflows/ci-results.yaml or
// ci-results-push.yaml, escaped>/runs`.
var statesCIResultsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/\.github(%2F|/)workflows(%2F|/)ci-results(-push)?\.yaml/runs$`)

// statesWorkflowRunsListing is the listing of a head's workflow runs,
// `/repos/{owner}/{repo}/actions/runs?head_sha=<head>`, which the CI reconcile pass sends for a
// head whose record lacks the facts of a suite of its runs.
var statesWorkflowRunsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs$`)

// statesWorkflowFile is the workflow file of every check run's workflow run: a pull request's run of
// ci.yaml.
const statesWorkflowFile = ".github/workflows/ci.yaml"

// statesCIEvidence is every read of a commit's CI evidence: its check runs, its check suites, its
// combined status or its statuses, and one check run or check suite by id.
var statesCIEvidence = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(commits/[^/]+/(check-runs|check-suites|status|statuses)|statuses/[^/]+|check-runs/[^/]+|check-suites/[^/]+)$`)

// statesCommitRead is a read of one commit's CI evidence, with its commit (the 2nd group) and what
// it reads (the 3rd).
var statesCommitRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/([^/]+)/(check-runs|check-suites|status|statuses)$`)

// statesGitHubRequest is one request the stand-in was sent.
type statesGitHubRequest struct {
	at           time.Time
	method, path string
	query        string
	// token is the credential the request carried: the bearer or the token, "" for none.
	token string
	// asked is the maker the request was attributed to as it was answered (makerAt), status the
	// status it was answered with.
	asked  string
	status int
}

// statesRun is one check run GitHub holds of a head, as its listing answers it.
type statesRun struct {
	id                       int64
	name, status, conclusion string
	startedAt, completedAt   time.Time
}

// statesPull is one pull request GitHub holds, as a read of it answers: open, unless closed says
// GitHub closed it, merged at mergedAt where merged says so.
type statesPull struct {
	number    int
	head      string
	branch    string
	title     string
	updatedAt time.Time
	closed    bool
	merged    bool
	mergedAt  time.Time
}

// statesGitHub is the stand-in: its URL, its log, the tokens it minted and, of those, the CI
// reconcile pass's with when it learned each, and what GitHub holds of each head and pull request.
type statesGitHub struct {
	t   *testing.T
	url string

	mu        sync.Mutex
	logged    []statesGitHubRequest
	minted    int
	reconcile map[string]time.Time
	runs      map[string][]statesRun
	pulls     map[int]statesPull
}

// startStatesGitHub starts the stand-in.
func startStatesGitHub(t *testing.T) *statesGitHub {
	t.Helper()
	g := &statesGitHub{t: t, reconcile: map[string]time.Time{}, runs: map[string][]statesRun{}, pulls: map[int]statesPull{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

// holds sets the check runs GitHub holds of head, which a read of its check runs answers.
func (g *statesGitHub) holds(head string, runs ...statesRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[head] = slices.Clone(runs)
}

// pull sets the pull request GitHub holds under its number, which a read of it answers.
func (g *statesGitHub) pull(pull statesPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[pull.number] = pull
}

// serve answers one request and logs it, at the moment it arrived.
func (g *statesGitHub) serve(w http.ResponseWriter, req *http.Request) {
	arrived := time.Now()
	body, _ := io.ReadAll(req.Body)
	token := statesCredential(req.Header.Get("Authorization"))
	path := req.URL.EscapedPath()
	g.mu.Lock()
	maker := g.makerLocked(token, path)
	g.mu.Unlock()
	status, answer := g.answer(maker, req.Method, path, req.URL.Query().Get("head_sha"), body)
	g.mu.Lock()
	g.logged = append(g.logged, statesGitHubRequest{at: arrived, method: req.Method, path: path, query: req.URL.RawQuery,
		token: token, asked: maker, status: status})
	g.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(answer)
}

// statesCredential is the bearer or token an Authorization header carries.
func statesCredential(header string) string {
	for _, scheme := range []string{"Bearer ", "bearer ", "token ", "Token "} {
		if rest, ok := strings.CutPrefix(header, scheme); ok {
			return strings.TrimSpace(rest)
		}
	}
	return ""
}

// statesIsJWT is whether token is a JWT, three base64url parts joined by dots, as the App's own
// credential is.
func statesIsJWT(token string) bool {
	parts := strings.Split(token, ".")
	return len(parts) == 3 && parts[0] != "" && parts[1] != "" && parts[2] != ""
}

// makerLocked attributes a request of token to path (the stand-in's header comment), learning a
// minted token as the CI reconcile pass's at its listing of the CI-results runs. g.mu is held.
func (g *statesGitHub) makerLocked(token, path string) string {
	_, reconciles := g.reconcile[token]
	switch {
	case token == "":
		return statesMakerNobody
	case statesIsJWT(token):
		return statesMakerApp
	case strings.HasPrefix(token, workflowAppToken):
		return statesMakerDaemon
	case reconciles:
		return statesMakerReconcile
	case !strings.HasPrefix(token, statesMintPrefix):
		return statesMakerNobody
	case statesCIResultsListing.MatchString(path):
		g.reconcile[token] = time.Now()
		return statesMakerReconcile
	case statesCIEvidence.MatchString(path):
		return statesMakerSettlement
	}
	return statesMakerIntake
}

// maker is what made request, by every token the stand-in has learned by now: a token learned as
// the CI reconcile pass's after a request of it was answered names that pass, whatever the
// request was attributed to then.
func (g *statesGitHub) maker(request statesGitHubRequest) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, reconciles := g.reconcile[request.token]; reconciles && request.asked == statesMakerIntake {
		return statesMakerReconcile
	}
	return request.asked
}

// awaitReconcileToken waits until the stand-in has learned a token of the CI reconcile pass at or
// after since -- the token of a Dispatch process started by then -- and fails the run naming what
// it waited for at within.
func (g *statesGitHub) awaitReconcileToken(since time.Time, within time.Duration) {
	g.t.Helper()
	deadline := time.Now().Add(within)
	for {
		g.mu.Lock()
		learned := false
		for _, at := range g.reconcile {
			learned = learned || !at.Before(since)
		}
		g.mu.Unlock()
		if learned {
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("the stand-in of GitHub saw no listing of the CI-results runs with a new token within %s, so it cannot tell the CI reconcile pass's token from the API client's: %s",
				within, g.summary(since))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// since is every request the stand-in was sent at or after from, each with its maker.
func (g *statesGitHub) since(from time.Time) []statesLoggedRequest {
	g.mu.Lock()
	logged := slices.Clone(g.logged)
	g.mu.Unlock()
	var out []statesLoggedRequest
	for _, request := range logged {
		if !request.at.Before(from) {
			out = append(out, statesLoggedRequest{statesGitHubRequest: request, maker: g.maker(request)})
		}
	}
	return out
}

// statesLoggedRequest is a request of the log with the maker it is attributed to now.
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

// settlement is each request since from that is attributed to state settlement.
func (g *statesGitHub) settlement(from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, request := range g.since(from) {
		if request.maker == statesMakerSettlement {
			out = append(out, request)
		}
	}
	return out
}

// readsOf is each request since from that reads head's CI evidence, by any maker.
func (g *statesGitHub) readsOf(head string, from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, request := range g.since(from) {
		if strings.Contains(request.path, head) || strings.Contains(request.query, head) {
			out = append(out, request)
		}
	}
	return out
}

// summary counts the requests since from by maker, for a case's line.
func (g *statesGitHub) summary(from time.Time) string {
	counts := map[string]int{}
	for _, request := range g.since(from) {
		counts[request.maker]++
	}
	if len(counts) == 0 {
		return "no request"
	}
	var parts []string
	for _, maker := range []string{statesMakerApp, statesMakerIntake, statesMakerReconcile, statesMakerDaemon, statesMakerSettlement, statesMakerNobody} {
		if counts[maker] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", maker, counts[maker]))
		}
	}
	return strings.Join(parts, ", ")
}

// answer is the stand-in's answer to a request of maker; headSHA is the request's head_sha query.
func (g *statesGitHub) answer(maker, method, path, headSHA string, body []byte) (int, any) {
	switch maker {
	case statesMakerSettlement:
		return http.StatusInternalServerError, map[string]any{"message": "the check states proof's stand-in answers every read attributable to state settlement 500"}
	case statesMakerApp:
		return g.appAnswer(method, path, body)
	case statesMakerReconcile, statesMakerIntake:
		return g.installationAnswer(method, path, headSHA)
	case statesMakerDaemon:
		return g.daemonAnswer(method, path)
	}
	return http.StatusUnauthorized, map[string]any{"message": "Bad credentials"}
}

// appAnswer answers the App's own requests: the installation of any repository, the installation's
// grant, the installations of the App and a token mint, whose token holds what the mint asked.
func (g *statesGitHub) appAnswer(method, path string, body []byte) (int, any) {
	installation := map[string]any{"id": statesInstallation, "app_id": 1, "app_slug": "check-states-proof",
		"account": map[string]any{"login": "acme"}, "permissions": statesInstallationGrant}
	switch {
	case method == http.MethodGet && strings.HasPrefix(path, "/repos/") && strings.HasSuffix(path, "/installation"):
		return http.StatusOK, installation
	case method == http.MethodGet && path == "/app/installations/"+strconv.Itoa(statesInstallation):
		return http.StatusOK, installation
	case method == http.MethodGet && path == "/app/installations":
		return http.StatusOK, []any{installation}
	case method == http.MethodPost && path == "/app/installations/"+strconv.Itoa(statesInstallation)+"/access_tokens":
		var asked struct {
			Permissions map[string]string `json:"permissions"`
		}
		_ = json.Unmarshal(body, &asked)
		g.mu.Lock()
		g.minted++
		token := statesMintPrefix + strconv.Itoa(g.minted)
		g.mu.Unlock()
		return http.StatusCreated, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": asked.Permissions}
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

// installationAnswer answers a read with an installation token: the installation's repositories,
// a pull request, its commits and the pull requests of a commit, the listing of the CI-results runs
// (none), the listing of headSHA's workflow runs (the workflow run of each check run holds set), and
// a head's check runs (what holds set), check suites (none) and statuses (none).
func (g *statesGitHub) installationAnswer(method, path, headSHA string) (int, any) {
	if method != http.MethodGet {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	if path == "/installation/repositories" {
		return http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{statesRepository(liveRepo)}}
	}
	if statesCIResultsListing.MatchString(path) {
		return http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}}
	}
	if statesWorkflowRunsListing.MatchString(path) {
		g.mu.Lock()
		held := slices.Clone(g.runs[headSHA])
		g.mu.Unlock()
		runs := make([]any, 0, len(held))
		for _, run := range held {
			runs = append(runs, statesWorkflowRunObject(headSHA, run))
		}
		return http.StatusOK, map[string]any{"total_count": len(runs), "workflow_runs": runs}
	}
	if match := statesCommitRead.FindStringSubmatch(path); match != nil {
		head := match[2]
		switch match[3] {
		case "check-runs":
			g.mu.Lock()
			held := slices.Clone(g.runs[head])
			g.mu.Unlock()
			runs := make([]any, 0, len(held))
			for _, run := range held {
				runs = append(runs, statesRunObject(head, run))
			}
			return http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": runs}
		case "check-suites":
			// Each run is the one run of its own suite (statesRunObject), which GitHub reports
			// completed once the run is.
			g.mu.Lock()
			held := slices.Clone(g.runs[head])
			g.mu.Unlock()
			suites := make([]any, 0, len(held))
			for _, run := range held {
				suite := map[string]any{
					"id": run.id + 1_000_000, "head_sha": head, "status": "in_progress", "conclusion": nil,
					"updated_at": run.startedAt.UTC().Format(time.RFC3339), "latest_check_runs_count": 1,
					"app": map[string]any{"id": 15368, "slug": "github-actions"},
				}
				if run.status == "completed" {
					suite["status"], suite["conclusion"] = "completed", run.conclusion
					suite["updated_at"] = run.completedAt.UTC().Format(time.RFC3339)
				}
				suites = append(suites, suite)
			}
			return http.StatusOK, map[string]any{"total_count": len(suites), "check_suites": suites}
		case "status":
			return http.StatusOK, map[string]any{"state": "pending", "statuses": []any{}, "total_count": 0}
		default:
			return http.StatusOK, []any{}
		}
	}
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo+"/pulls/")
	if ours {
		number, tail, _ := strings.Cut(rest, "/")
		n, err := strconv.Atoi(number)
		g.mu.Lock()
		pull, held := g.pulls[n]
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

// daemonAnswer answers the daemon's own reads, as the whole-daemon proofs' stand-ins do: each
// repository with default branch main, each pull request the run holds, open at its head and
// mergeable, with no reviews, and a GraphQL root that knows no pull request.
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
	case isRepository && len(parts) == 3 && parts[2] == "pulls":
		g.mu.Lock()
		var listed []any
		for _, pull := range g.pulls {
			listed = append(listed, statesPullObject(pull))
		}
		g.mu.Unlock()
		return http.StatusOK, listed
	case isRepository && len(parts) >= 4 && parts[2] == "pulls":
		n, err := strconv.Atoi(parts[3])
		g.mu.Lock()
		pull, held := g.pulls[n]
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

// statesRepository is a repository as GitHub's REST answers it.
func statesRepository(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{"full_name": full, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
}

// statesPullObject is pull as GitHub's REST answers a read of it: open on main at its head, from a
// branch of the repository itself, mergeable and clean, unless pull says GitHub closed or merged it.
func statesPullObject(pull statesPull) map[string]any {
	object := map[string]any{
		"number": pull.number, "state": "open", "title": pull.title, "body": "",
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number),
		"updated_at": pull.updatedAt.UTC().Format(time.RFC3339),
		"mergeable":  true, "mergeable_state": "clean", "merged": false, "draft": false,
		"user": map[string]any{"login": "check-states-author"},
		"base": map[string]any{"ref": "main", "repo": statesRepository(liveRepo)},
		"head": map[string]any{"ref": pull.branch, "sha": pull.head, "repo": statesRepository(liveRepo)},
	}
	if pull.closed || pull.merged {
		object["state"], object["closed_at"] = "closed", pull.updatedAt.UTC().Format(time.RFC3339)
	}
	if pull.merged {
		object["merged"], object["merged_at"] = true, pull.mergedAt.UTC().Format(time.RFC3339)
		object["merge_commit_sha"] = headCommit(pull.head, "merge")
		object["merged_by"] = map[string]any{"login": "check-states-author"}
	}
	return object
}

// statesRunObject is run of head as a listing of check runs answers it, and as the check_run object
// of a webhook carries it.
func statesRunObject(head string, run statesRun) map[string]any {
	object := map[string]any{
		"id": run.id, "name": run.name, "head_sha": head, "status": run.status,
		"html_url":    fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, run.id),
		"details_url": fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, run.id),
		"started_at":  run.startedAt.UTC().Format(time.RFC3339),
		"app":         map[string]any{"id": 15368, "slug": "github-actions"},
		"check_suite": map[string]any{"id": statesSuiteOf(run)},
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

// statesSuiteOf is the check suite of run: the suite of the one workflow run that made it.
func statesSuiteOf(run statesRun) int64 {
	return run.id + 1_000_000
}

// statesWorkflowRunObject is the workflow run that made run at head, as the listing of a head's
// workflow runs answers it and as the workflow_run object of a webhook carries it: its id, run's
// check suite, the workflow file, the event pull_request and its one attempt, started as run started.
// These are the facts of the suite the CI record needs before Dispatch reads a run of an open
// pull request's current head.
func statesWorkflowRunObject(head string, run statesRun) map[string]any {
	started := run.startedAt.UTC().Format(time.RFC3339)
	return map[string]any{
		"id": run.id + 2_000_000, "name": "ci", "check_suite_id": statesSuiteOf(run), "head_sha": head,
		"path": statesWorkflowFile, "event": "pull_request", "run_attempt": 1,
		"run_started_at": started, "updated_at": started,
	}
}
