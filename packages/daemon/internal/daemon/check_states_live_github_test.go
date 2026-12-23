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
)

// The stand-in of GitHub's REST API that every process of the check states proof calls: the run's
// Dispatch, through the GitHub App the run gives it (DISPATCH_GITHUB_API_BASE), and the daemon,
// through the workflow's App tokens (overrides.githubAPI). The listener is given no GitHub API at
// all and calls none. It is githubtest's fake, whose switch below is the proof's own.
//
// The stand-in logs each request it is sent, with when, what was asked, how it answered and what
// made it, and a case reads that log (statesGitHub.since). What made a request is read off its
// User-Agent and the credential it carries, the parts of a request each of these clients sets
// apart:
//
//   - the User-Agent envoy-dispatch-ci-repair: Dispatch's CI repair step, which reads from GitHub
//     each object Dispatch's CI record is owed, with an App client of its own that marks each of
//     its requests so, its token mints included (cmd/dispatch's ciRepairUserAgent);
//   - the User-Agent envoy-dispatch-ci-backfill: `envoy-dispatch ci-backfill`, an operator's run,
//     whose client marks each of its requests so (cmd/dispatch's ciBackfillUserAgent);
//   - with neither, an App JWT (`Bearer <header>.<claims>.<signature>`): Dispatch's App itself,
//     looking up an installation or minting an installation token, which every client of
//     Dispatch does before it reads;
//   - the daemon's workflow token (workflowAppToken, workflowTokenRecorder's lease): the daemon's
//     own reads;
//   - an installation token the stand-in minted, with neither User-Agent: the client of Dispatch's
//     API (cmd/dispatch), which the delivery intakes, the delivery reconcile with its CI-results
//     repair, and the API routes share and which is the only GitHub client a part of the server's
//     API, the check states settler among them, can reach. Such a request is attributed by its path
//     alone, never by its token, since every part of the server that holds that client carries the
//     same token: a listing of the runs of the CI-results workflows (contracts.CIResultsPath and
//     CIResultsPushPath) is the CI-results repair's, which the delivery reconcile lists in every
//     pass, and the rig waits for one before any case drives a head (awaitReconcileToken); every
//     other request is the API client's.
//
// A request of the API client's token that reads a commit's CI evidence -- its check runs, its
// check suites or its commit statuses, or one check run or check suite -- is attributable to state
// settlement, since no part of the server reads them with that client: the settler and the results
// routes read Dispatch's CI record. The stand-in answers each such request 500 and logs it as state
// settlement's. So a settler that read GitHub for its states would read GitHub's 500 and leave its
// line in the log, which every case reads. The API client's other reads (a pull request, its
// commits, the installation's repositories) are logged as the delivery intake's and answered, and
// the CI-results repair's listings and the repair's and the backfill's requests are answered as
// GitHub answers them. GET /rate_limit, which the backfill reads its limit from, is answered and
// left out of every count, as Dispatch's counter of GitHub calls leaves it out. Every answer
// carries X-RateLimit-Limit, X-RateLimit-Remaining and X-RateLimit-Reset, as GitHub's do and as
// the backfill requires.
// The applicability group's window repositories use the window stand-in instead.
//
// What GitHub holds of each head the case tells the stand-in (holds): the check runs it answers a
// read of that head's check runs with, and with each run its check suite and its workflow run
// (statesRun), which a read of the head's suites or workflow runs, or of one of them by its id,
// answers. Every other head holds none.

// The makers a request of the stand-in's log is attributed to.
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

// The User-Agents of the CI repair's client and the backfill's, as cmd/dispatch names them
// (ciRepairUserAgent, ciBackfillUserAgent), which this module cannot import.
const (
	statesRepairAgent   = "envoy-dispatch-ci-repair"
	statesBackfillAgent = "envoy-dispatch-ci-backfill"
)

// statesRateLimit is the hourly limit every answer names in X-RateLimit-Limit, of which each says
// one call is used.
const statesRateLimit = 5000

// statesInstallation is the one installation of the run's App, on every repository.
const statesInstallation = 1

// statesMintPrefix opens each installation token the stand-in mints.
const statesMintPrefix = "ghs_checkstates_"

// statesInstallationGrant is what the installation grants the App: every read Dispatch asks for,
// the commit statuses among them, which the backfill lists.
var statesInstallationGrant = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read",
	"statuses": "read",
}

// statesCIResultsListing is the listing of a CI-results workflow's runs, which only the CI-results
// repair sends: `/repos/{owner}/{repo}/actions/workflows/<.github/workflows/ci-results.yaml or
// ci-results-push.yaml, escaped>/runs`.
var statesCIResultsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/\.github(%2F|/)workflows(%2F|/)ci-results(-push)?\.yaml/runs$`)

// statesCIEvidence is every read of a commit's CI evidence: its check runs, its check suites, its
// combined status or its statuses, one check run or check suite by id, and a suite's runs.
var statesCIEvidence = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(commits/[^/]+/(check-runs|check-suites|status|statuses)|statuses/[^/]+|check-runs/[^/]+|check-suites/[^/]+(/check-runs)?)$`)

// statesCommitRead is a read of one commit's CI evidence, with its commit (the 2nd group) and what
// it reads (the 3rd).
var statesCommitRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/([^/]+)/(check-runs|check-suites|status|statuses)$`)

// statesGitHubRequest is one request the stand-in was sent.
type statesGitHubRequest struct {
	at           time.Time
	method, path string
	query        string
	// token is the credential the request carried: the bearer or the token, "" for none; agent its
	// User-Agent.
	token, agent string
	// asked is the maker the request is attributed to (statesMaker), status the status it was
	// answered with.
	asked  string
	status int
}

// statesRun is one check run GitHub holds of a head, as its listing answers it. Each run of the proof
// is GitHub Actions' and alone in its check suite, whose one workflow run attempt it is the job of
// (suiteID, workflowRunID), so the suite and the workflow run are in the run's status.
type statesRun struct {
	id                       int64
	name, status, conclusion string
	startedAt, completedAt   time.Time
}

// suiteID is the id of run's check suite.
func (run statesRun) suiteID() int64 { return run.id + 1_000_000 }

// workflowRunID is the id of the workflow run whose attempt 1 run's suite is.
func (run statesRun) workflowRunID() int64 { return run.id + 2_000_000 }

// updatedAt is when run last changed: its completion, else its start.
func (run statesRun) updatedAt() time.Time {
	if !run.completedAt.IsZero() {
		return run.completedAt
	}
	return run.startedAt
}

// statesPull is one pull request GitHub holds. It is open unless state is closed or it merged.
// body is its description, where a standalone `Dispatch: <key>` line claims its issue for the
// merge bot (statesClaim).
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

// statesClaim is the body of a pull request that claims issue key, as a Legion pull request's
// does: the merge bot and its window read an issue's checks only for a pull request that claims
// the issue by a link or by this line, never by its title.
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

// statesGitHub is the stand-in: its URL, its log, how many tokens it minted, when it was sent each
// listing of the CI-results runs, what GitHub holds of each head and pull request, the branch of
// each head a pull request was at, and the window and land stand-ins a case's stack adds.
type statesGitHub struct {
	t   *testing.T
	url string

	mu        sync.Mutex
	logged    []statesGitHubRequest
	minted    int
	listings  []time.Time
	runs      map[string][]statesRun
	pulls     map[statesPullKey]statesPull
	branches  map[string]string
	window    *rankWindowGitHub
	land      *statesLandGitHub
}

// startStatesGitHub starts the stand-in.
func startStatesGitHub(t *testing.T) *statesGitHub {
	t.Helper()
	g := &statesGitHub{t: t, runs: map[string][]statesRun{}, pulls: map[statesPullKey]statesPull{},
		branches: map[string]string{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

// holds sets the check runs GitHub holds of head, which a read of its check runs answers.
func (g *statesGitHub) holds(head string, runs ...statesRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[head] = slices.Clone(runs)
}

// pull sets the pull request GitHub holds under its number, which a read of it answers, and keeps
// its branch as its head's, which the head's suites and workflow runs name.
func (g *statesGitHub) pull(pull statesPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[statesPullKey{repo: pull.repository(), number: pull.number}] = pull
	g.branches[pull.head] = pull.branch
}

// heldAt is the check runs GitHub holds of head, and the branch a pull request was at there.
func (g *statesGitHub) heldAt(head string) ([]statesRun, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs[head]), g.branches[head]
}

// heldRun is a run GitHub holds for which is answers true, with its head and that head's branch,
// and false where GitHub holds no such run.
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

// serve answers one request and logs it, at the moment it arrived. Every answer carries GitHub's
// rate limit headers: statesRateLimit, one call of it used, reset in an hour.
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
		!strings.HasSuffix(path, "/installation") && !statesCIResultsListing.MatchString(path)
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

// makerLocked attributes a request of token and agent, its User-Agent, to path (the stand-in's
// header comment), noting when it was sent a listing of the CI-results runs. g.mu is held.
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

// awaitReconcileToken waits until the stand-in has been sent a listing of the CI-results runs at
// or after since -- the CI-results repair of a Dispatch process started by then has run a pass --
// and fails the run naming what it waited for at within.
func (g *statesGitHub) awaitReconcileToken(since time.Time, within time.Duration) {
	g.t.Helper()
	deadline := time.Now().Add(within)
	for {
		g.mu.Lock()
		listed := slices.ContainsFunc(g.listings, func(at time.Time) bool { return !at.Before(since) })
		g.mu.Unlock()
		if listed {
			return
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("the stand-in of GitHub saw no listing of the CI-results runs within %s, so no pass of Dispatch's CI-results repair has run: %s",
				within, g.summary(since))
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// since is every request the stand-in was sent at or after from, each with its maker, but each read
// of GET /rate_limit, which no count holds.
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

// statesLoggedRequest is a request of the log with the maker it is attributed to.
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
	return g.by(statesMakerSettlement, from)
}

// by is each request since from that maker made.
func (g *statesGitHub) by(maker string, from time.Time) []statesLoggedRequest {
	var out []statesLoggedRequest
	for _, request := range g.since(from) {
		if request.maker == maker {
			out = append(out, request)
		}
	}
	return out
}

// readsOf is each request since from that reads head's CI evidence, by any maker: a read of the
// head's check runs, suites, statuses or combined status, a listing of its workflow runs (head_sha),
// or a read by its id of a check run, a check suite (or its runs) or a workflow run GitHub holds at
// the head.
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
	for _, maker := range []string{statesMakerApp, statesMakerIntake, statesMakerReconcile, statesMakerRepair, statesMakerBackfill, statesMakerDaemon, statesMakerSettlement, statesMakerNobody} {
		if counts[maker] > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", maker, counts[maker]))
		}
	}
	return strings.Join(parts, ", ")
}

// answer is the stand-in's answer to a request of maker, carrying token, for path with query: an
// App JWT's as the App's own, whichever client sent it.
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

// appAnswer answers the App's own requests: the installation of any repository, the installation's
// grant, the installations of the App and a token mint, whose token holds what the mint asked.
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

// statesObjectRead is a read of one check run or check suite by its id, or a listing of a suite's
// newest-attempt runs (its /check-runs): the kind (the 1st group), the id (the 2nd) and the listing
// (the 3rd).
var statesObjectRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(check-runs|check-suites)/([0-9]+)(/check-runs)?$`)

// statesWorkflowRunRead is a read of one workflow run at its newest attempt, or at one attempt: its
// id (the 1st group) and the attempt (the 3rd).
var statesWorkflowRunRead = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs/([0-9]+)(/attempts/([0-9]+))?$`)

// statesWorkflowRunsListing is the listing of a repository's workflow runs, which a head_sha query
// narrows to one head's.
var statesWorkflowRunsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs$`)

// installationAnswer answers a read with an installation token: the installation's repositories,
// a pull request, its commits and the pull requests of a commit, the token's rate limit, the
// listing of the CI-results runs (none), and of what holds set of a head: its check runs, its check
// suites and its workflow runs, listed or each read by its id, its statuses (none) and its combined
// status (pending). A page after the first of a listing lists nothing.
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

// statesRepositoryID is the id GitHub gives liveRepo, under any case spelling of its name: every
// delivery and answer names it, and Dispatch's CI record keeps it on each row.
const statesRepositoryID = 4242

// statesRepository is a repository as GitHub's REST answers it.
func statesRepository(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{"id": statesRepositoryID, "full_name": full, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
}

// statesPullObject is pull as GitHub's REST answers a read of it: open on main at its head, from a
// branch of its repository, mergeable and clean, unless pull says GitHub closed or merged it.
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

// statesRunObject is run of head as a listing of check runs or a read of the run answers it, and as
// the check_run object of a webhook carries it: its html_url is the job's page under its workflow
// run, as GitHub Actions gives it, which names the workflow run a suite with none is read by.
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

// statesWorkflowPath is the workflow file of every workflow run of the proof.
const statesWorkflowPath = ".github/workflows/ci.yaml"

// statesSuiteObject is the check suite of run at head, on branch, as a read of it or a listing of
// the head's suites answers it, and as a check_suite webhook carries it: GitHub Actions' suite of
// the one run, created at the run's start, in the run's status, counting it.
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

// statesWorkflowRunObject is attempt 1 of the workflow run of run's suite at head, on branch, as a
// read of it or a listing of the head's workflow runs answers it, and as a workflow_run webhook
// carries it: a pull_request run of statesWorkflowPath, in the run's status.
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

// statesPullRefs is the pull_requests member of a webhook of pull's head: the pull request of a
// branch of the repository itself, as GitHub lists it on the head's check runs, suites and
// workflow runs.
func statesPullRefs(pull statesPull, head string) []any {
	return []any{map[string]any{
		"number": pull.number,
		"head":   map[string]any{"ref": pull.branch, "sha": head},
		"base":   map[string]any{"ref": "main"},
	}}
}

// checkSuiteHook is the check_suite delivery `completed` of run's suite at pull's head, as GitHub
// sends it to every App the repository's webhooks serve once the suite's runs have all ended.
func checkSuiteHook(pull statesPull, head string, run statesRun) map[string]any {
	suite := statesSuiteObject(head, pull.branch, run)
	suite["pull_requests"] = statesPullRefs(pull, head)
	return map[string]any{
		"action": "completed", "check_suite": suite, "repository": statesRepositoryHook(),
		"sender": map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

// workflowRunHook is the workflow_run delivery `completed` of the workflow run of run's suite at
// pull's head, as GitHub sends it once the attempt's jobs have all ended.
func workflowRunHook(pull statesPull, head string, run statesRun) map[string]any {
	workflowRun := statesWorkflowRunObject(head, pull.branch, run)
	workflowRun["pull_requests"] = statesPullRefs(pull, head)
	return map[string]any{
		"action": "completed", "workflow_run": workflowRun, "repository": statesRepositoryHook(),
		"sender": map[string]any{"login": "check-states-author", "type": "User"},
	}
}
