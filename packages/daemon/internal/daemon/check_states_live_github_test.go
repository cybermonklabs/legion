//go:build e2e

package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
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
//   - an installation token the stand-in minted, with neither User-Agent. Dispatch has two other
//     clients of the App, each minting and keeping its own token (cmd/dispatch: the API's, which
//     the delivery intakes, the delivery reconcile and the API routes share and which is the only
//     GitHub client a part of the server's API, the check states settler among them, can reach;
//     and the CI reconcile pass's own, ciReconciler). A token is the CI reconcile pass's once the
//     stand-in has seen it list the runs of the CI-results workflows (contracts.CIResultsPath and
//     CIResultsPushPath), which that pass alone lists, after its heads, in every pass
//     (cireconcile's readCIResultsRuns). The rig waits for that listing before any case drives a
//     head (awaitReconcileToken), so every read of a head the pass makes carries a token the
//     stand-in already knows as the pass's. Every other minted token is the API client's.
//
// A request of the API client's token that reads a commit's CI evidence -- its check runs, its
// check suites or its commit statuses, or one check run or check suite -- is attributable to state
// settlement, since no part of the server reads them with that client: the settler and the results
// routes read Dispatch's CI record. The stand-in answers each such request 500 and logs it as state
// settlement's. So a settler that read GitHub for its states would read GitHub's 500 and leave its
// line in the log, which every case reads. The API client's other reads (a pull request, its
// commits, the installation's repositories) are logged as the delivery intake's and answered, and
// the CI reconcile pass's, the repair's and the backfill's are answered as GitHub answers them. GET
// /rate_limit, which the backfill reads its limit from, is answered and left out of every count, as
// Dispatch's counter of GitHub calls leaves it out. Every answer carries X-RateLimit-Limit,
// X-RateLimit-Remaining and X-RateLimit-Reset, as GitHub's do and as the backfill requires.
//
// What GitHub holds of each head the case tells the stand-in (holds): the check runs it answers a
// read of that head's check runs with, and with each run its check suite and its workflow run
// (statesRun), which a read of the head's suites or workflow runs, or of one of them by its id,
// answers. Every other head holds none.

// The makers a request of the stand-in's log is attributed to.
const (
	statesMakerApp        = "dispatch-app"
	statesMakerReconcile  = "ci-reconcile"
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

// statesCIResultsListing is the listing of a CI-results workflow's runs, which only the CI reconcile
// pass sends: `/repos/{owner}/{repo}/actions/workflows/<.github/workflows/ci-results.yaml or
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

// statesGitHub is the stand-in: its URL, its log, how many tokens it minted and, of those, the CI
// reconcile pass's with when it learned each, what GitHub holds of each head and pull request, and
// the branch of each head a pull request was at.
type statesGitHub struct {
	t   *testing.T
	url string

	mu        sync.Mutex
	logged    []statesGitHubRequest
	minted    int
	reconcile map[string]time.Time
	runs      map[string][]statesRun
	pulls     map[int]statesPull
	branches  map[string]string
}

// startStatesGitHub starts the stand-in.
func startStatesGitHub(t *testing.T) *statesGitHub {
	t.Helper()
	g := &statesGitHub{t: t, reconcile: map[string]time.Time{}, runs: map[string][]statesRun{}, pulls: map[int]statesPull{},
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
	g.pulls[pull.number] = pull
	g.branches[pull.head] = pull.branch
}

// heldAt is the check runs GitHub holds of head, and the branch a pull request was at there.
func (g *statesGitHub) heldAt(head string) ([]statesRun, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs[head]), g.branches[head]
}

// heldRun is a run GitHub holds that is reports as the one asked for, with its head and that head's
// branch, and false where it holds none.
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
	status, answer := g.answer(maker, token, req.Method, path, req.URL.Query(), body)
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
// header comment), learning a minted token as the CI reconcile pass's at its listing of the
// CI-results runs. g.mu is held.
func (g *statesGitHub) makerLocked(token, agent, path string) string {
	_, reconciles := g.reconcile[token]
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

// since is every request the stand-in was sent at or after from, each with its maker, but each read
// of GET /rate_limit, which no count holds.
func (g *statesGitHub) since(from time.Time) []statesLoggedRequest {
	g.mu.Lock()
	logged := slices.Clone(g.logged)
	g.mu.Unlock()
	var out []statesLoggedRequest
	for _, request := range logged {
		if !request.at.Before(from) && request.path != "/rate_limit" {
			out = append(out, statesLoggedRequest{statesGitHubRequest: request, maker: g.maker(request)})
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
		return http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{statesRepository(liveRepo)}}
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

// statesRepositoryID is the id GitHub gives liveRepo, under any case spelling of its name: every
// delivery and answer names it, and Dispatch's CI record keeps it on each row.
const statesRepositoryID = 4242

// statesRepository is a repository as GitHub's REST answers it.
func statesRepository(full string) map[string]any {
	owner, name, _ := strings.Cut(full, "/")
	return map[string]any{"id": statesRepositoryID, "full_name": full, "name": name, "owner": map[string]any{"login": owner}, "default_branch": "main"}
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
// the one run, in the run's status, counting it.
func statesSuiteObject(head, branch string, run statesRun) map[string]any {
	object := map[string]any{
		"id": run.suiteID(), "head_sha": head, "head_branch": branch, "status": run.status, "conclusion": nil,
		"latest_check_runs_count": 1, "app": map[string]any{"id": 15368, "slug": "github-actions"},
		"updated_at": run.updatedAt().UTC().Format(time.RFC3339), "pull_requests": []any{},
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
