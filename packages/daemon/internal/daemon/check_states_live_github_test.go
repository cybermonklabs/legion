//go:build e2e

package daemon

import (
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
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
// made it, and a case reads that log (statesGitHub.since). What made a request is read off the
// credential it carries, the one part of a request each of these clients sets apart:
//
//   - an App JWT (`Bearer <header>.<claims>.<signature>`): Dispatch's App itself, looking up an
//     installation or minting an installation token, which every client of Dispatch does before
//     it reads;
//   - the daemon's workflow token (workflowAppToken, workflowTokenRecorder's lease): the daemon's
//     own reads;
//   - an installation token the stand-in minted. Dispatch has two clients of the App, each minting
//     and keeping its own token (cmd/dispatch: the API's, which the delivery intakes, the
//     architecture importer and the API routes share and which is the only GitHub client a part
//     of the server's API, the check states settler among them, can reach; and the CI reconcile
//     pass's own, ciReconciler). Each mint answers a token of its own, and a token is the CI
//     reconcile pass's once the stand-in has seen it list the runs of the CI-results workflows
//     (contracts.CIResultsPath and CIResultsPushPath), which that pass alone lists, after its
//     heads, in every pass (cireconcile's readCIResultsRuns). The rig waits for that listing
//     before any case drives a head (awaitReconcileToken), so every read of a head the pass makes
//     carries a token the stand-in already knows as the pass's. A Dispatch a case starts again has
//     a pass with a new token, whose first pass reads the heads it holds before it lists. The case
//     tells the stand-in a new process comes (expectNewProcess): until a token minted since then
//     lists, a read of CI evidence with such a token is answered as the pass's would be, and once
//     the listing names the pass's token, each such read of another token is state settlement's
//     (maker), a token being one client's for its whole life. Every other minted token is the API
//     client's.
//
// A request of the API client's token that reads a commit's CI evidence -- its check runs, its
// check suites, its commit statuses or its GitHub Actions workflow runs, or one check run -- is
// attributable to state settlement, since no other part of the server reads them with that
// client: the results route's read of a check's runs (api's readCIRuns) is the one other, and no
// case reads that route. The stand-in answers each such request 500 and logs it as state
// settlement's. So a settler that read GitHub for its states, as deriveCIResults reads the check
// runs at main, would read GitHub's 500 and leave its line in the log, which every case reads. The
// API client's other reads (a pull request, its commits, the installation's repositories, and the
// repository, its branch main, the commit main names, that commit's `.dispatch` tree and the blob
// of its `.dispatch/ci-checks.yaml`, which the architecture importer reads) are logged as the
// delivery intake's and answered.
//
// What GitHub holds of each head the case tells the stand-in: the check runs it answers a read of
// that head's check runs with (holds), the GitHub Actions workflow runs it answers a listing of the
// head's workflow runs with (holdsWorkflowRuns), and the commit statuses it answers a read of the
// head's statuses with, newest first (holdsStatuses), or that it refuses that read
// (refuseStatuses). Every other head holds none. The repository's branch main names a commit of the
// stand-in's own, and a case moves it to a new commit whose `.dispatch/ci-checks.yaml` holds what
// it says (commitCIChecks).

// The makers a request of the stand-in's log is attributed to.
const (
	statesMakerApp        = "dispatch-app"
	statesMakerReconcile  = "ci-reconcile"
	statesMakerSettlement = "state-settlement"
	statesMakerIntake     = "dispatch-api-client"
	statesMakerDaemon     = "daemon"
	statesMakerNobody     = "unattributed"
	// statesMakerPending is a read of CI evidence made with a token minted since a case announced
	// a new Dispatch process, before the pass of that process listed: maker resolves it.
	statesMakerPending = "new-process"
)

// statesInstallation is the one installation of the run's App, on every repository.
const statesInstallation = 1

// statesMintPrefix opens each installation token the stand-in mints.
const statesMintPrefix = "ghs_checkstates_"

// statesActionsApp is GitHub Actions' App, which every check run is of unless a case names another.
const statesActionsApp = 15368

// statesInstallationGrant is what the installation grants the App: every read Dispatch asks for,
// Commit statuses among them, so the CI reconcile pass reads each head's statuses as it reads its
// check runs and check suites.
var statesInstallationGrant = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read", "metadata": "read", "pull_requests": "read",
	"statuses": "read",
}

// statesCIResultsListing is the listing of a CI-results workflow's runs, which only the CI reconcile
// pass sends: `/repos/{owner}/{repo}/actions/workflows/<.github/workflows/ci-results.yaml or
// ci-results-push.yaml, escaped>/runs`.
var statesCIResultsListing = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/workflows/\.github(%2F|/)workflows(%2F|/)ci-results(-push)?\.yaml/runs$`)

// statesCIEvidence is every read of a commit's CI evidence named by its path: its check runs, its
// check suites, its combined status or its statuses, and one check run or check suite by id.
var statesCIEvidence = regexp.MustCompile(`^/repos/[^/]+/[^/]+/(commits/[^/]+/(check-runs|check-suites|status|statuses)|statuses/[^/]+|check-runs/[^/]+|check-suites/[^/]+)$`)

// statesCommitRead is a read of one commit's CI evidence, with its commit (the 2nd group) and what
// it reads (the 3rd).
var statesCommitRead = regexp.MustCompile(`^/repos/([^/]+/[^/]+)/commits/([^/]+)/(check-runs|check-suites|status|statuses)$`)

// statesWorkflowRunsPath is the listing of a repository's GitHub Actions workflow runs, which a
// head_sha in its query makes a read of one commit's CI evidence (statesHeadWorkflowRuns).
var statesWorkflowRunsPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs$`)

// statesHeadWorkflowRuns is the head a listing of workflow runs reads, "" for a request that is no
// such listing.
func statesHeadWorkflowRuns(path, query string) string {
	if !statesWorkflowRunsPath.MatchString(path) {
		return ""
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return ""
	}
	return values.Get("head_sha")
}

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

// statesRun is one check run GitHub holds of a head, as its listing answers it: its suite is the
// check suite it runs in (its id plus a million where the case names none), and its app the App
// that made it (GitHub Actions where the case names none).
type statesRun struct {
	id                       int64
	name, status, conclusion string
	startedAt, completedAt   time.Time
	suite, app               int64
}

// suiteID is the id of run's check suite.
func (run statesRun) suiteID() int64 {
	if run.suite != 0 {
		return run.suite
	}
	return run.id + 1_000_000
}

// appID is the id of the App that made run.
func (run statesRun) appID() int64 {
	if run.app != 0 {
		return run.app
	}
	return statesActionsApp
}

// statesWorkflowRun is one GitHub Actions workflow run GitHub holds of a head: its id, the check
// suite it runs as, the event that started it, and its status and conclusion.
type statesWorkflowRun struct {
	id, suite                 int64
	event, status, conclusion string
}

// statesAccount is a GitHub account as a status names its creator.
type statesAccount struct {
	login string
	id    int64
}

// statesStatus is one commit status GitHub holds of a head: its context, its state, when GitHub
// created it, to the second as GitHub's clock writes it, and the account that created it.
type statesStatus struct {
	context, state string
	createdAt      time.Time
	creator        statesAccount
}

// statesPull is one pull request GitHub holds, as a read of it answers.
type statesPull struct {
	number    int
	head      string
	branch    string
	title     string
	updatedAt time.Time
}

// statesRawAnswer is an answer the stand-in writes as it is, not as JSON: the commit a read of a
// branch's commit answers under `Accept: application/vnd.github.sha`.
type statesRawAnswer string

// statesGitHub is the stand-in: its URL, its log, the tokens it minted and, of those, the CI
// reconcile pass's with when it learned each, what GitHub holds of each head and pull request, and
// the commits branch main has named, each with its `.dispatch/ci-checks.yaml` ("" for none).
type statesGitHub struct {
	t   *testing.T
	url string

	mu              sync.Mutex
	logged          []statesGitHubRequest
	minted          int
	mintedAt        map[string]time.Time
	newProcessAt    time.Time
	reconcile       map[string]time.Time
	runs            map[string][]statesRun
	workflowRuns    map[string][]statesWorkflowRun
	statuses        map[string][]statesStatus
	refusedStatuses map[string]bool
	heldReads       map[string]*statesHeldRead
	pulls           map[int]statesPull
	main            string
	ciChecks        map[string]string
}

// startStatesGitHub starts the stand-in, with branch main at a commit that holds no `.dispatch`.
func startStatesGitHub(t *testing.T) *statesGitHub {
	t.Helper()
	g := &statesGitHub{t: t, reconcile: map[string]time.Time{}, mintedAt: map[string]time.Time{}, runs: map[string][]statesRun{},
		workflowRuns: map[string][]statesWorkflowRun{}, statuses: map[string][]statesStatus{}, refusedStatuses: map[string]bool{},
		heldReads: map[string]*statesHeldRead{}, pulls: map[int]statesPull{}, main: headCommit(liveRepo, "main 0"), ciChecks: map[string]string{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.serve})
	return g
}

// holds sets the check runs GitHub holds of head, which a read of its check runs answers.
func (g *statesGitHub) holds(head string, runs ...statesRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[head] = slices.Clone(runs)
}

// holdsWorkflowRuns sets the workflow runs GitHub holds of head, which a listing of the
// repository's workflow runs at that head answers.
func (g *statesGitHub) holdsWorkflowRuns(head string, runs ...statesWorkflowRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowRuns[head] = slices.Clone(runs)
}

// holdsStatuses sets the commit statuses GitHub holds of head, which a read of its statuses
// answers in the order given: newest first, as GitHub lists them, unless a case lists them
// otherwise on purpose.
func (g *statesGitHub) holdsStatuses(head string, statuses ...statesStatus) {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := slices.Clone(statuses)
	g.statuses[head] = held
}

// refuseStatuses makes GitHub refuse a read of head's statuses, as it refuses a token whose
// installation's Commit statuses grant was taken away while the token lives.
func (g *statesGitHub) refuseStatuses(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refusedStatuses[head] = true
}

// statesHeldRead is a read of one head's statuses the stand-in holds open (holdNextStatusesRead):
// arrived is closed when the read arrives, and the read is answered, with what GitHub held of the
// head when it arrived, once let is called.
type statesHeldRead struct {
	arrived   chan struct{}
	release   chan struct{}
	letOnce   sync.Once
	arrivedAt time.Time
}

// let answers the held read; a second call does nothing.
func (h *statesHeldRead) let() {
	h.letOnce.Do(func() { close(h.release) })
}

// holdNextStatusesRead makes the stand-in hold the next read of head's statuses that it answers
// from what GitHub holds, which only the CI reconcile's reads reach: that read is answered with
// the statuses GitHub held when it arrived, as GitHub answers a request it began before a newer
// status was created, and only once the case lets it go. Every later read is answered at once.
func (g *statesGitHub) holdNextStatusesRead(head string) *statesHeldRead {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := &statesHeldRead{arrived: make(chan struct{}), release: make(chan struct{})}
	g.heldReads[head] = held
	return held
}

// pull sets the pull request GitHub holds under its number, which a read of it answers.
func (g *statesGitHub) pull(pull statesPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[pull.number] = pull
}

// commitCIChecks moves branch main to a new commit whose `.dispatch/ci-checks.yaml` holds content,
// and answers the commit and the file's blob id.
func (g *statesGitHub) commitCIChecks(content string) (commit, blob string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	commit = headCommit(liveRepo, "main "+strconv.Itoa(len(g.ciChecks)+1))
	g.ciChecks[commit] = content
	g.main = commit
	return commit, statesBlobID(content)
}

// statesBlobID is the id git gives a blob of content.
func statesBlobID(content string) string {
	sum := sha1.Sum([]byte("blob " + strconv.Itoa(len(content)) + "\x00" + content))
	return hex.EncodeToString(sum[:])
}

// serve answers one request and logs it, at the moment it arrived.
func (g *statesGitHub) serve(w http.ResponseWriter, req *http.Request) {
	arrived := time.Now()
	body, _ := io.ReadAll(req.Body)
	token := statesCredential(req.Header.Get("Authorization"))
	path := req.URL.EscapedPath()
	g.mu.Lock()
	maker := g.makerLocked(token, path, req.URL.RawQuery)
	g.mu.Unlock()
	status, answer := g.answer(maker, req.Method, path, req.URL.RawQuery, body)
	g.mu.Lock()
	g.logged = append(g.logged, statesGitHubRequest{at: arrived, method: req.Method, path: path, query: req.URL.RawQuery,
		token: token, asked: maker, status: status})
	g.mu.Unlock()
	if raw, ok := answer.(statesRawAnswer); ok {
		w.Header().Set("Content-Type", "application/vnd.github.sha; charset=utf-8")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, string(raw))
		return
	}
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

// makerLocked attributes a request of token to path and query (the stand-in's header comment),
// learning a minted token as the CI reconcile pass's at its listing of the CI-results runs. g.mu is
// held.
func (g *statesGitHub) makerLocked(token, path, query string) string {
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
	case g.awaitingNewPassLocked(token) && (statesCIEvidence.MatchString(path) || statesHeadWorkflowRuns(path, query) != ""):
		return statesMakerPending
	case statesCIEvidence.MatchString(path), statesHeadWorkflowRuns(path, query) != "":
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
	_, reconciles := g.reconcile[request.token]
	switch {
	case reconciles && (request.asked == statesMakerIntake || request.asked == statesMakerSettlement || request.asked == statesMakerPending):
		return statesMakerReconcile
	case request.asked == statesMakerPending:
		return statesMakerSettlement
	}
	return request.asked
}

// expectNewProcess tells the stand-in that a case is about to start a Dispatch process, whose
// pass's token it will learn only at that pass's first listing.
func (g *statesGitHub) expectNewProcess() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.newProcessAt = time.Now()
}

// awaitingNewPassLocked is whether token was minted since the case announced a new process and no
// token minted since then has listed the CI-results runs yet. g.mu is held.
func (g *statesGitHub) awaitingNewPassLocked(token string) bool {
	if g.newProcessAt.IsZero() || g.mintedAt[token].Before(g.newProcessAt) {
		return false
	}
	for learned, at := range g.reconcile {
		if !at.Before(g.newProcessAt) && !g.mintedAt[learned].Before(g.newProcessAt) {
			return false
		}
	}
	return true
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

// answer is the stand-in's answer to a request of maker.
func (g *statesGitHub) answer(maker, method, path, query string, body []byte) (int, any) {
	switch maker {
	case statesMakerSettlement:
		return http.StatusInternalServerError, map[string]any{"message": "the check states proof's stand-in answers every read attributable to state settlement 500"}
	case statesMakerApp:
		return g.appAnswer(method, path, body)
	case statesMakerReconcile, statesMakerIntake, statesMakerPending:
		return g.installationAnswer(method, path, query)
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
		g.mintedAt[token] = time.Now()
		g.mu.Unlock()
		return http.StatusCreated, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": asked.Permissions}
	}
	return http.StatusNotFound, map[string]any{"message": "Not Found"}
}

// installationAnswer answers a read with an installation token: the installation's repositories,
// a pull request, its commits and the pull requests of a commit, the listing of the CI-results runs
// (none), a head's check runs (what holds set), check suites (none), combined status (none) and
// statuses (what holdsStatuses set, or refuseStatuses' refusal), the workflow runs of a head (what
// holdsWorkflowRuns set), and what the architecture importer reads of the repository
// (repositoryAnswer).
func (g *statesGitHub) installationAnswer(method, path, query string) (int, any) {
	if method != http.MethodGet {
		return http.StatusNotFound, map[string]any{"message": "Not Found"}
	}
	if path == "/installation/repositories" {
		return http.StatusOK, map[string]any{"total_count": 1, "repositories": []any{statesRepository(liveRepo)}}
	}
	if statesCIResultsListing.MatchString(path) {
		return http.StatusOK, map[string]any{"total_count": 0, "workflow_runs": []any{}}
	}
	if head := statesHeadWorkflowRuns(path, query); head != "" {
		g.mu.Lock()
		held := slices.Clone(g.workflowRuns[head])
		g.mu.Unlock()
		runs := make([]any, 0, len(held))
		for _, run := range held {
			runs = append(runs, statesWorkflowRunObject(head, run))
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
			g.mu.Lock()
			held := slices.Clone(g.runs[head])
			g.mu.Unlock()
			suites := statesSuiteObjects(head, held)
			return http.StatusOK, map[string]any{"total_count": len(suites), "check_suites": suites}
		case "status":
			return http.StatusOK, map[string]any{"state": "pending", "statuses": []any{}, "total_count": 0}
		default:
			g.mu.Lock()
			refused, held := g.refusedStatuses[head], slices.Clone(g.statuses[head])
			hold := g.heldReads[head]
			if hold != nil {
				delete(g.heldReads, head)
				hold.arrivedAt = time.Now()
			}
			g.mu.Unlock()
			if hold != nil {
				close(hold.arrived)
				<-hold.release
			}
			if refused {
				return http.StatusForbidden, map[string]any{"message": "Resource not accessible by integration"}
			}
			statuses := make([]any, 0, len(held))
			for _, status := range held {
				statuses = append(statuses, statesStatusObject(head, status))
			}
			return http.StatusOK, statuses
		}
	}
	if rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo); ours {
		if status, answer, answered := g.repositoryAnswer(rest); answered {
			return status, answer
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

// repositoryAnswer answers what the architecture importer reads of liveRepo, rest being the path
// after `/repos/<liveRepo>`: the repository itself, the exact ref of branch main, the commit main
// names (as its bare sha), a commit's `.dispatch` tree, which lists `ci-checks.yaml` where
// commitCIChecks gave that commit one, and that file's blob. A commit with no `.dispatch` answers
// its tree 404, as GitHub answers a path the commit does not hold. answered is false for any other
// path.
func (g *statesGitHub) repositoryAnswer(rest string) (status int, answer any, answered bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	notFound := map[string]any{"message": "Not Found"}
	switch {
	case rest == "":
		return http.StatusOK, statesRepository(liveRepo), true
	case rest == "/git/ref/heads/main":
		return http.StatusOK, map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": g.main, "type": "commit"}}, true
	case rest == "/commits/main":
		return http.StatusOK, statesRawAnswer(g.main), true
	}
	if tree, ok := strings.CutPrefix(rest, "/git/trees/"); ok {
		name, err := url.PathUnescape(tree)
		if err != nil {
			return http.StatusNotFound, notFound, true
		}
		commit, dir, _ := strings.Cut(name, ":")
		content, held := g.ciChecks[commit]
		if dir != ".dispatch" || !held {
			return http.StatusNotFound, notFound, true
		}
		return http.StatusOK, map[string]any{"sha": headCommit(liveRepo, "tree "+statesBlobID(content)), "truncated": false, "tree": []any{
			map[string]any{"path": "ci-checks.yaml", "mode": "100644", "type": "blob", "sha": statesBlobID(content), "size": len(content)},
		}}, true
	}
	if blob, ok := strings.CutPrefix(rest, "/git/blobs/"); ok {
		for _, content := range g.ciChecks {
			if statesBlobID(content) == blob {
				return http.StatusOK, map[string]any{"sha": blob, "size": len(content), "encoding": "base64",
					"content": base64.StdEncoding.EncodeToString([]byte(content))}, true
			}
		}
		return http.StatusNotFound, notFound, true
	}
	return 0, nil, false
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
// branch of the repository itself, mergeable and clean.
func statesPullObject(pull statesPull) map[string]any {
	return map[string]any{
		"number": pull.number, "state": "open", "title": pull.title, "body": "",
		"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", liveRepo, pull.number),
		"updated_at": pull.updatedAt.UTC().Format(time.RFC3339),
		"mergeable":  true, "mergeable_state": "clean", "merged": false, "draft": false,
		"user": map[string]any{"login": "check-states-author"},
		"base": map[string]any{"ref": "main", "repo": statesRepository(liveRepo)},
		"head": map[string]any{"ref": pull.branch, "sha": pull.head, "repo": statesRepository(liveRepo)},
	}
}

// statesAppSlug is the slug GitHub names app by in a check run's or check suite's app.
func statesAppSlug(app int64) string {
	if app == statesActionsApp {
		return "github-actions"
	}
	return "acme-deployer"
}

// statesRunObject is run of head as a listing of check runs answers it, and as the check_run object
// of a webhook carries it.
func statesRunObject(head string, run statesRun) map[string]any {
	object := map[string]any{
		"id": run.id, "name": run.name, "head_sha": head, "status": run.status,
		"html_url":    fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, run.id),
		"details_url": fmt.Sprintf("https://github.com/%s/runs/%d", liveRepo, run.id),
		"started_at":  run.startedAt.UTC().Format(time.RFC3339),
		"app":         map[string]any{"id": run.appID(), "slug": statesAppSlug(run.appID())},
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

// statesSuiteObjects is the check suite of each of runs, as GitHub's listing of a head's check
// suites answers them: one for each suite a run names, of the run's App, named by its id and slug,
// with the count of its runs, completed once every run of it is, with the conclusion of its last
// run then, updated at the newest start or end of its runs, so two reads of an unchanged suite
// answer the same facts, and with a listed pull request so no suite reads as a workflow run waiting
// for approval.
func statesSuiteObjects(head string, runs []statesRun) []any {
	type suite struct {
		app        int64
		open       bool
		conclusion string
		last       int64
		count      int
		updated    time.Time
	}
	held := map[int64]*suite{}
	var order []int64
	for _, run := range runs {
		id := run.suiteID()
		s, seen := held[id]
		if !seen {
			s = &suite{app: run.appID()}
			held[id] = s
			order = append(order, id)
		}
		s.count++
		if run.status != "completed" {
			s.open = true
		}
		if run.id > s.last {
			s.last, s.conclusion = run.id, run.conclusion
		}
		for _, changed := range []time.Time{run.startedAt, run.completedAt} {
			if changed.After(s.updated) {
				s.updated = changed
			}
		}
	}
	suites := make([]any, 0, len(order))
	for _, id := range order {
		s := held[id]
		object := map[string]any{"id": id, "head_sha": head, "app": map[string]any{"id": s.app, "slug": statesAppSlug(s.app)},
			"status": "completed", "conclusion": s.conclusion, "latest_check_runs_count": s.count,
			"updated_at": s.updated.UTC().Format(time.RFC3339), "pull_requests": []any{map[string]any{"number": 1}}}
		if s.open {
			object["status"], object["conclusion"] = "in_progress", nil
		}
		suites = append(suites, object)
	}
	return suites
}

// statesWorkflowRunObject is run of head as a listing of workflow runs answers it, and as the
// workflow_run object of a webhook carries it, of the workflow .github/workflows/ci.yaml.
func statesWorkflowRunObject(head string, run statesWorkflowRun) map[string]any {
	object := map[string]any{
		"id": run.id, "name": "CI", "path": ".github/workflows/ci.yaml", "event": run.event,
		"status": run.status, "head_sha": head, "check_suite_id": run.suite, "run_attempt": 1,
		"html_url":        fmt.Sprintf("https://github.com/%s/actions/runs/%d", liveRepo, run.id),
		"created_at":      time.Now().UTC().Format(time.RFC3339),
		"updated_at":      time.Now().UTC().Format(time.RFC3339),
		"repository":      statesRepository(liveRepo),
		"head_repository": statesRepository(liveRepo),
	}
	if run.conclusion != "" {
		object["conclusion"] = run.conclusion
	} else {
		object["conclusion"] = nil
	}
	return object
}

// statesStatusObject is status of head as a read of the head's statuses answers it: with its
// creator, and with no id, which no case reads.
func statesStatusObject(head string, status statesStatus) map[string]any {
	created := status.createdAt.UTC().Format(time.RFC3339)
	return map[string]any{
		"url":         fmt.Sprintf("https://api.github.com/repos/%s/statuses/%s", liveRepo, head),
		"state":       status.state,
		"description": status.context + " " + status.state,
		"target_url":  fmt.Sprintf("https://ci.acme.example/%s/%s", status.context, head),
		"context":     status.context,
		"created_at":  created,
		"updated_at":  created,
		"creator":     map[string]any{"login": status.creator.login, "id": status.creator.id, "type": "User"},
	}
}
