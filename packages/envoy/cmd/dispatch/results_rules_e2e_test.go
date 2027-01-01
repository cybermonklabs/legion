package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchlog"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/advisorystore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

const (
	rulesOwner   = "acme"
	rulesName    = "widgets"
	rulesRepo    = rulesOwner + "/" + rulesName
	rulesOwnRepo = "acme/gadgets"
)

const rulesSession = "0195d1a0-7388-7000-8000-0000000073e2"

const (
	rulesActionsApp     = 15368
	rulesActionsAppSlug = "github-actions"
	rulesOtherApp       = 57789
	rulesOtherAppSlug   = "codeql"
	rulesOwnCIApp       = 99999
	rulesOwnCIAppSlug   = "acme-ci"
)

const rulesNegativeControl = "Broke the check's command and watched its run fail."

const rulesEmptyTree = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"

var rulesBackgroundLeases = []string{
	"architecture-import", "ci-reconcile", "ci-verify", "delivery-reconcile", "merge-window-reconcile", "webhook-redelivery",
}

var rulesInstallations = map[string]int64{
	rulesRepo:              77,
	"acme/bench":           78,
	"cybermonklabs/legion": 79,
	"acme/infra":           80,
}

type rulesGitHub struct {
	t  *testing.T
	mu sync.Mutex

	branches map[string]map[string]string

	files map[string]*string

	runs map[string][]map[string]any

	failedRuns, failedWorkflowRuns map[string]int

	workflowRuns map[string][]rulesWorkflowRun

	requests []string

	hold *rulesHold
}

func newRulesGitHub(t *testing.T) *rulesGitHub {
	return &rulesGitHub{
		t: t, branches: map[string]map[string]string{}, files: map[string]*string{}, runs: map[string][]map[string]any{},
		failedRuns: map[string]int{}, failedWorkflowRuns: map[string]int{}, workflowRuns: map[string][]rulesWorkflowRun{},
	}
}

type rulesHold struct {
	blob             string
	reached, release chan struct{}
	taken            bool
}

func rulesObjectID(text string) string {
	sum := sha1.Sum([]byte(text))
	return hex.EncodeToString(sum[:])
}

func rulesHead(repo, head string) string { return repo + "@" + head }

func (g *rulesGitHub) setMain(commit, checksFile string) { g.setMainOf(rulesRepo, commit, checksFile) }

func (g *rulesGitHub) setMainOf(repo, commit, checksFile string) {
	g.setBranchOf(repo, "main", commit, &checksFile)
}

func (g *rulesGitHub) setMainWithNoFile(commit string) { g.setBranchOf(rulesRepo, "main", commit, nil) }

func (g *rulesGitHub) setBranchOf(repo, branch, commit string, checksFile *string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.branches[repo] == nil {
		g.branches[repo] = map[string]string{}
	}
	g.branches[repo][branch] = commit
	g.files[rulesHead(repo, commit)] = checksFile
}

func (g *rulesGitHub) setRuns(repo, head string, runs ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.runs[rulesHead(repo, head)] = runs
	delete(g.failedRuns, rulesHead(repo, head))
}

func (g *rulesGitHub) failRuns(repo, head string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failedRuns[rulesHead(repo, head)] = status
}

func (g *rulesGitHub) setWorkflowRuns(repo, head string, runs ...rulesWorkflowRun) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.workflowRuns[rulesHead(repo, head)] = runs
	delete(g.failedWorkflowRuns, rulesHead(repo, head))
}

func (g *rulesGitHub) failWorkflowRuns(repo, head string, status int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failedWorkflowRuns[rulesHead(repo, head)] = status
}

func (g *rulesGitHub) holdBlob(checksFile string) *rulesHold {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.hold = &rulesHold{blob: rulesObjectID(checksFile), reached: make(chan struct{}), release: make(chan struct{})}
	return g.hold
}

func (g *rulesGitHub) served() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.requests)
}

func (g *rulesGitHub) record(r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	request := r.Method + " " + r.URL.Path
	if r.URL.RawQuery != "" {
		request += "?" + r.URL.RawQuery
	}
	g.requests = append(g.requests, request)
}

func (g *rulesGitHub) heldRead(r *http.Request) *rulesHold {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.hold == nil || g.hold.taken || r.Method != http.MethodGet || !strings.HasSuffix(r.URL.Path, "/git/blobs/"+g.hold.blob) {
		return nil
	}
	g.hold.taken = true
	return g.hold
}

func rulesCheckRun(id int64, name, conclusion string, appID int64, appSlug string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "completed", "conclusion": conclusion,
		"completed_at": "2026-12-03T10:00:00Z",
		"html_url":     fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id),
		"output":       map[string]any{"title": nil, "summary": nil},
		"app":          map[string]any{"id": appID, "slug": appSlug},
	}
}

func rulesRunningRun(id int64, name string) map[string]any {
	return map[string]any{
		"id": id, "name": name, "status": "in_progress", "conclusion": nil, "completed_at": nil,
		"html_url": fmt.Sprintf("https://github.com/%s/runs/%d", rulesRepo, id),
		"output":   map[string]any{"title": nil, "summary": nil},
		"app":      map[string]any{"id": rulesActionsApp, "slug": rulesActionsAppSlug},
	}
}

func rulesSuiteRun(id int64, name, conclusion string, suite int64, startedAt string) map[string]any {
	run := rulesRunningRun(id, name)
	if conclusion != "" {
		run = rulesCheckRun(id, name, conclusion, rulesActionsApp, rulesActionsAppSlug)
	}
	run["check_suite"] = map[string]any{"id": suite}
	run["started_at"] = nil
	if startedAt != "" {
		run["started_at"] = startedAt
	}
	return run
}

type rulesWorkflowRun struct {
	ID           int64  `json:"id"`
	CheckSuiteID int64  `json:"check_suite_id"`
	Path         string `json:"path"`
	Event        string `json:"event"`
	RunAttempt   int    `json:"run_attempt"`
	RunStartedAt string `json:"run_started_at"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
}

func (r rulesWorkflowRun) status() string {
	switch {
	case r.Status != "":
		return r.Status
	case r.Conclusion != "":
		return "completed"
	}
	return "queued"
}

func (r rulesWorkflowRun) listed(repo, head string) map[string]any {
	return map[string]any{
		"id": r.ID, "name": path.Base(r.Path), "check_suite_id": r.CheckSuiteID, "path": r.Path, "event": r.Event,
		"run_attempt": r.RunAttempt, "run_started_at": nullable(r.RunStartedAt), "status": r.status(),
		"conclusion": nullable(r.Conclusion), "head_sha": head,
		"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, r.ID),
	}
}

func nullable(text string) any {
	if text == "" {
		return nil
	}
	return text
}

func rulesRepoPath(path string) (repo, rest string, ok bool) {
	tail, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return "", "", false
	}
	parts := strings.SplitN(tail, "/", 3)
	if len(parts) < 2 {
		return "", "", false
	}
	if len(parts) == 3 {
		rest = "/" + parts[2]
	}
	return parts[0] + "/" + parts[1], rest, true
}

func rulesInstallation(id int64, repo string) map[string]any {
	owner, _, _ := strings.Cut(repo, "/")
	return map[string]any{
		"id": id, "app_id": 4242, "app_slug": "results-rules", "account": map[string]any{"login": owner},
		"permissions": map[string]string{"checks": "read", "contents": "read", "metadata": "read", "pull_requests": "read"},
	}
}

func (g *rulesGitHub) serve(w http.ResponseWriter, r *http.Request) {
	if hold := g.heldRead(r); hold != nil {
		close(hold.reached)
		select {
		case <-hold.release:
		case <-r.Context().Done():
			return
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	target := r.URL.Path
	switch {
	case r.Method == http.MethodGet && target == "/app/installations":
		_, _ = io.WriteString(w, "[]")
		return
	case r.Method == http.MethodGet && target == "/app":
		_, _ = io.WriteString(w, `{"id":4242,"slug":"results-rules"}`)
		return
	case r.Method == http.MethodPost && target == "/graphql":
		g.serveRollups(w, r)
		return
	}
	if installation, ok := strings.CutPrefix(target, "/app/installations/"); ok {
		g.serveInstallation(w, r, installation)
		return
	}
	repo, rest, ok := rulesRepoPath(target)
	if !ok {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	installation, installed := rulesInstallations[repo]
	branches := g.branches[repo]
	refBranch, refAsked := strings.CutPrefix(rest, "/git/ref/heads/")
	headBranch, headAsked := strings.CutPrefix(rest, "/commits/")
	switch {
	case r.Method == http.MethodGet && rest == "/installation" && !installed:
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	case !installed || r.Method != http.MethodGet:
		githubtest.Unexpected(g.t, w, r)
	case rest == "/installation":
		_ = json.NewEncoder(w).Encode(rulesInstallation(installation, repo))
	case rest == "":
		_ = json.NewEncoder(w).Encode(map[string]any{"id": installation, "full_name": repo, "default_branch": "main"})
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-runs"):
		g.serveRuns(w, r, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-runs"))
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/check-suites"):
		g.serveSuites(w, r, repo, strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/check-suites"))
	case strings.HasPrefix(rest, "/commits/") && strings.HasSuffix(rest, "/status"):

		_ = json.NewEncoder(w).Encode(map[string]any{
			"state": "pending", "sha": strings.TrimSuffix(strings.TrimPrefix(rest, "/commits/"), "/status"), "total_count": 0, "statuses": []any{},
		})
	case rest == "/actions/runs" && r.URL.Query().Get("head_sha") != "":
		g.serveWorkflowRuns(w, r, repo, r.URL.Query().Get("head_sha"))
	case len(branches) == 0:
		githubtest.Unexpected(g.t, w, r)
	case refAsked && branches[refBranch] != "":
		_ = json.NewEncoder(w).Encode(map[string]any{"ref": "refs/heads/" + refBranch, "object": map[string]any{"sha": branches[refBranch]}})
	case headAsked && branches[headBranch] != "":

		_, _ = io.WriteString(w, branches[headBranch])
	case strings.HasPrefix(rest, "/git/trees/"):
		g.serveTree(w, r, repo, strings.TrimPrefix(rest, "/git/trees/"))
	case strings.HasPrefix(rest, "/git/blobs/"):
		g.serveBlob(w, r, repo, strings.TrimPrefix(rest, "/git/blobs/"))
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *rulesGitHub) serveInstallation(w http.ResponseWriter, r *http.Request, named string) {
	number, mint := strings.CutSuffix(named, "/access_tokens")
	for repo, installation := range rulesInstallations {
		if strconv.FormatInt(installation, 10) != number {
			continue
		}
		switch {
		case mint && r.Method == http.MethodPost:
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": "ghs_results_rules_" + number, "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
			})
		case !mint && r.Method == http.MethodGet:
			_ = json.NewEncoder(w).Encode(rulesInstallation(installation, repo))
		default:
			githubtest.Unexpected(g.t, w, r)
		}
		return
	}
	githubtest.Unexpected(g.t, w, r)
}

func rulesPage[T any](w http.ResponseWriter, r *http.Request, items []T) []T {
	query := r.URL.Query()
	perPage, page := 30, 1
	if asked, err := strconv.Atoi(query.Get("per_page")); err == nil && asked > 0 {
		perPage = asked
	}
	if asked, err := strconv.Atoi(query.Get("page")); err == nil && asked > 0 {
		page = asked
	}
	start := min((page-1)*perPage, len(items))
	end := min(start+perPage, len(items))
	if end < len(items) {
		githubtest.LinkNextPage(w, r, page+1)
	}
	return items[start:end]
}

func (g *rulesGitHub) serveRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	if status, failed := g.failedRuns[rulesHead(repo, head)]; failed {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": http.StatusText(status)})
		return
	}
	runs := g.runs[rulesHead(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPage(w, r, runs) {
		run = maps.Clone(run)
		run["head_sha"] = head
		listed = append(listed, run)
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "check_runs": listed})
}

func (g *rulesGitHub) serveSuites(w http.ResponseWriter, r *http.Request, repo, head string) {
	if status, failed := g.failedRuns[rulesHead(repo, head)]; failed {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": http.StatusText(status)})
		return
	}
	var suites []map[string]any
	byID := map[string]map[string]any{}
	for _, run := range g.runs[rulesHead(repo, head)] {
		listed, ok := run["check_suite"].(map[string]any)
		if !ok {
			continue
		}
		id := fmt.Sprint(listed["id"])
		suite, held := byID[id]
		if !held {
			suite = map[string]any{"id": listed["id"], "head_sha": head, "status": "completed", "conclusion": "success", "app": run["app"], "latest_check_runs_count": 0}
			byID[id] = suite
			suites = append(suites, suite)
		}
		suite["latest_check_runs_count"] = suite["latest_check_runs_count"].(int) + 1
		switch {
		case run["status"] != "completed":
			suite["status"], suite["conclusion"] = "in_progress", nil
		case suite["status"] == "completed" && rulesFailed(run):
			suite["conclusion"] = "failure"
		}
	}
	listed := append([]map[string]any{}, rulesPage(w, r, suites)...)
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(suites), "check_suites": listed})
}

func rulesFailed(run map[string]any) bool {
	switch run["conclusion"] {
	case "success", "neutral", "skipped":
		return false
	}
	return true
}

func (g *rulesGitHub) serveRollups(w http.ResponseWriter, r *http.Request) {
	var asked struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	data := map[string]any{}
	for i := 0; ; i++ {
		index := strconv.Itoa(i)
		owner, ownerNamed := asked.Variables["o"+index].(string)
		name, nameNamed := asked.Variables["n"+index].(string)
		sha, shaNamed := asked.Variables["s"+index].(string)
		if !ownerNamed || !nameNamed || !shaNamed {
			break
		}
		var rollup any
		if runs := g.runs[rulesHead(owner+"/"+name, sha)]; len(runs) > 0 {
			state := "SUCCESS"
			for _, run := range runs {
				if run["status"] != "completed" {
					state = "PENDING"
					break
				}
				if rulesFailed(run) {
					state = "FAILURE"
				}
			}
			rollup = map[string]any{"state": state}
		}
		data["h"+index] = map[string]any{"object": map[string]any{"statusCheckRollup": rollup}}
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func (g *rulesGitHub) serveWorkflowRuns(w http.ResponseWriter, r *http.Request, repo, head string) {
	if status, failed := g.failedWorkflowRuns[rulesHead(repo, head)]; failed {
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"message": http.StatusText(status)})
		return
	}
	runs := g.workflowRuns[rulesHead(repo, head)]
	listed := []map[string]any{}
	for _, run := range rulesPage(w, r, runs) {
		listed = append(listed, run.listed(repo, head))
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(runs), "workflow_runs": listed})
}

func (g *rulesGitHub) serveTree(w http.ResponseWriter, r *http.Request, repo, named string) {
	commit, directory, _ := strings.Cut(named, ":")
	checksFile, given := g.files[rulesHead(repo, commit)]
	switch {
	case given && directory == ".dispatch":
		entries := []map[string]any{{"path": "architecture", "mode": "040000", "type": "tree", "sha": rulesEmptyTree}}
		if checksFile != nil {
			entries = append(entries, map[string]any{
				"path": "ci-checks.yaml", "mode": "100644", "type": "blob", "sha": rulesObjectID(*checksFile), "size": len(*checksFile),
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesObjectID(".dispatch of " + commit), "truncated": false, "tree": entries})
	case given && directory == ".dispatch/architecture":
		_ = json.NewEncoder(w).Encode(map[string]any{"sha": rulesEmptyTree, "truncated": false, "tree": []any{}})
	default:
		githubtest.Unexpected(g.t, w, r)
	}
}

func (g *rulesGitHub) serveBlob(w http.ResponseWriter, r *http.Request, repo, id string) {
	for commit, checksFile := range g.files {
		if strings.HasPrefix(commit, repo+"@") && checksFile != nil && rulesObjectID(*checksFile) == id {
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": id, "size": len(*checksFile), "encoding": "base64",
				"content": base64.StdEncoding.EncodeToString([]byte(*checksFile)),
			})
			return
		}
	}
	githubtest.Unexpected(g.t, w, r)
}

type rulesServer struct {
	process   *dispatchProcess
	database  *store.Store
	github    *rulesGitHub
	listener  *rulesListener
	natsURL   string
	publisher *envoybustest.Client
	leases    *pgx.Conn

	env      map[string]string
	bun, cli string
}

func startRulesServer(t *testing.T) *rulesServer {
	t.Helper()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s names no Postgres server: these tests run envoy-dispatch on a database of their own there", storetest.DatabaseURLEnv)
	}
	bun, cli := e2eDispatchCLI(t)
	github := newRulesGitHub(t)
	githubURL := githubtest.Server(t, githubtest.Spec{Record: github.record, Handle: github.serve})
	database := storetest.Open(t)
	leases := holdBackgroundLeases(t, database.Pool.Config().ConnString())
	_, natsURL := testnats.Start(t)
	envoybustest.ProvisionURL(t, natsURL, 1)
	env := githubAppEnv(t, githubURL)
	env["DISPATCH_TEST_CI_RECONCILE_INTERVAL"] = "1s"
	env["DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE"] = clock.DeadlineAt(testwait.GiveUpAt(t)).String()
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, "envoy-dispatch", process)
	process.waitHealthy(t)
	listener := startRulesListener(t, natsURL)
	publisher, err := envoybustest.Connect([]string{natsURL}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect the publisher: %v", err)
	}
	t.Cleanup(publisher.Close)
	return &rulesServer{
		process: process, database: database, github: github, listener: listener, natsURL: natsURL,
		publisher: publisher, leases: leases, env: env, bun: bun, cli: cli,
	}
}

func (s *rulesServer) reconcileOnce(t *testing.T) string {
	t.Helper()
	passLine := logLine("ci reconcile pass")
	before := len(s.process.linesMatching(passLine))
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_unlock($1, hashtext($2))`, advisorystore.LeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("give back the lease ci-reconcile: %v", err)
	}
	testwait.Eventually(t, "the CI reconcile loop to take its lease", func() bool {
		var taken bool

		err := s.database.Pool.QueryRow(t.Context(), `select exists (select 1 from pg_locks
			where locktype = 'advisory' and granted and objsubid = 2 and classid = $1::int4::oid and objid = hashtext($2)::oid
			and database = (select oid from pg_database where datname = current_database()))`,
			advisorystore.LeaseNamespace, "ci-reconcile").Scan(&taken)
		return err == nil && taken || len(s.process.linesMatching(passLine)) > before
	})
	if _, err := s.leases.Exec(t.Context(), `select pg_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, "ci-reconcile"); err != nil {
		t.Fatalf("take the lease ci-reconcile again: %v", err)
	}
	var lines []dispatchlog.Line
	testwait.Eventually(t, "the CI reconcile pass to log its line", func() bool {
		lines = s.process.linesMatching(passLine)
		return len(lines) > before
	})
	t.Logf("the CI reconcile pass: %s", lines[before].Raw)
	return lines[before].Raw
}

func attemptsRecord(t *testing.T, records natsgo.KeyValue, number int, head string) (cirecord.State, bool) {
	t.Helper()
	return attemptsRecordOf(t, records, rulesOwner, rulesName, number, head)
}

func attemptsRecordOf(t *testing.T, records natsgo.KeyValue, owner, name string, number int, head string) (cirecord.State, bool) {
	t.Helper()
	key := cirecord.Key(owner, name, strconv.Itoa(number), head)
	entry, err := records.Get(key)
	if errors.Is(err, natsgo.ErrKeyNotFound) {
		return cirecord.State{}, false
	}
	if err != nil {
		t.Fatalf("read the CI record %s: %v", key, err)
	}
	var state cirecord.State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode the CI record %s: %v: %s", key, err, entry.Value())
	}
	return state, true
}

func (s *rulesServer) attemptsSettled(t *testing.T, records natsgo.KeyValue, issue string, number int, head string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the listener to settle the record of #%d at %s", number, head), func() (string, bool) {
		state, found := attemptsRecord(t, records, number, head)
		return fmt.Sprintf("found %t, settled_emitted %t, emitted_count %d", found, state.SettledEmitted, state.EmittedCount), found && state.SettledEmitted
	})
	testnats.AwaitConsumed(t, s.publisher.JS(), testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable, "Dispatch's delivery intake to take every envelope")
	testwait.Eventually(t, "no check states mark of "+issue+" to be due", func() bool {
		var due int
		err := s.database.Pool.QueryRow(t.Context(), `select count(*) from check_states_owed where issue_key = $1 and due_at <= now()`, issue).Scan(&due)
		return err == nil && due == 0
	})
}

func (s *rulesServer) startAnother(t *testing.T, label string) *dispatchProcess {
	t.Helper()
	process := startDispatchProcessWith(t, s.database.Pool.Config().ConnString(), dispatchOptions{Env: s.env, SigningKey: rulesSigningKey})
	logOutputOnFailure(t, label, process)
	process.waitHealthy(t)
	return process
}

const rulesSigningKey = "results-rules-signing-key"

const rulesWebhookSecret = "results-rules-webhook-secret"

const rulesListenerAPIToken = "results-rules-listener"

var rulesDeliveries atomic.Int64

type rulesListener struct {
	process *cmdtest.Process
	port    int
}

func startRulesListener(t *testing.T, natsURL string) *rulesListener {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Dir: "../listener"}))
	cmd.Dir = t.TempDir()
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(held.Port), "ENVOY_LISTEN_HOST=127.0.0.1", "ENVOY_MACHINE_ID=results-rules",
		"NATS_URLS=" + natsURL, "ENVOY_API_TOKEN=" + rulesListenerAPIToken,
		"ENVOY_WEBHOOKS=github", "ENVOY_GITHUB_WEBHOOK_SECRET=" + rulesWebhookSecret, "ENVOY_REVIEWER_APP_ID=1",
		// The tests wait out this quiet time after the last delivery of each head whose settle they need.
		"ENVOY_CI_DEBOUNCE=1s",
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &rulesListener{process: cmdtest.Start(t, "the listener", cmd), port: held.Port}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of the listener:\n%s", listener.process.Output.String())
		}
	})
	testwait.Until(t, "the listener to answer /healthz 200", func() (string, bool) {
		select {
		case <-listener.process.Exited:
			return "the listener exited:\n" + listener.process.Output.String(), true
		default:
		}
		response, err := dispatchTestClient.Get(listener.url("/healthz"))
		if err != nil {
			return err.Error(), false
		}
		defer response.Body.Close()
		body, _ := io.ReadAll(response.Body)
		return fmt.Sprintf("%d %s", response.StatusCode, body), response.StatusCode == http.StatusOK
	})
	select {
	case <-listener.process.Exited:
		t.Fatalf("the listener exited during its start:\n%s", listener.process.Output.String())
	default:
	}

	testwait.Until(t, "the listener to take a ping delivery", func() (string, bool) {
		status, answer, err := listener.send(testwait.Context(t), "ping", map[string]any{"zen": "Keep it logically awesome.", "hook_id": 1})
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("%d %s", status, answer), status >= 200 && status <= 299
	})
	return listener
}

func (l *rulesListener) url(path string) string {
	return "http://127.0.0.1:" + strconv.Itoa(l.port) + path
}

func (l *rulesListener) postGitHubWebhook(t *testing.T, event string, payload any) {
	t.Helper()
	status, answer, err := l.send(testwait.Context(t), event, payload)
	if err != nil {
		t.Fatal(err)
	}
	if status < 200 || status > 299 {
		t.Fatalf("the listener answered the %s delivery %d %s, want 2xx", event, status, answer)
	}
}

func (l *rulesListener) send(ctx context.Context, event string, payload any) (int, []byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return 0, nil, fmt.Errorf("encode the %s delivery: %w", event, err)
	}
	mac := hmac.New(sha256.New, []byte(rulesWebhookSecret))
	mac.Write(body)
	delivery := fmt.Sprintf("results-rules-%d-%d", time.Now().UnixNano(), rulesDeliveries.Add(1))
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, l.url("/webhook/github"), bytes.NewReader(body))
	if err != nil {
		return 0, nil, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	response, err := dispatchTestClient.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("post the %s delivery %s to the listener: %w", event, delivery, err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, answer, nil
}

func rulesPullRequests(repo, head string, number int) (branch string, pullRequests []any) {
	if number == 0 {
		return "main", []any{}
	}
	_, name, _ := strings.Cut(repo, "/")
	branch = fmt.Sprintf("legion/pr-%d", number)
	repository := map[string]any{"name": name, "url": "https://api.github.com/repos/" + repo}
	return branch, []any{map[string]any{
		"number": number, "url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repo, number),
		"head": map[string]any{"ref": branch, "sha": head, "repo": repository},
		"base": map[string]any{"ref": "main", "sha": rulesObjectID("base of " + head), "repo": repository},
	}}
}

func rulesRepository(repo string) map[string]any {
	owner, name, _ := strings.Cut(repo, "/")
	return map[string]any{"id": rulesInstallations[repo], "name": name, "full_name": repo, "owner": map[string]any{"login": owner}}
}

func rulesWorkflowRunWebhook(repo, head string, pullRequest int, action string, run rulesWorkflowRun) map[string]any {
	status := run.Status
	if status == "" {
		status = map[string]string{"requested": "queued", "in_progress": "in_progress", "completed": "completed"}[action]
	}
	conclusion := ""
	if status == "completed" {
		conclusion = run.Conclusion
	}
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	repository := rulesRepository(repo)
	return map[string]any{
		"action": action,
		"workflow_run": map[string]any{
			"id": run.ID, "name": path.Base(run.Path), "path": run.Path, "head_sha": head, "head_branch": branch,
			"event": run.Event, "status": status, "conclusion": nullable(conclusion),
			"run_attempt": run.RunAttempt, "run_started_at": nullable(run.RunStartedAt), "check_suite_id": run.CheckSuiteID,
			"pull_requests": pullRequests, "head_repository": repository, "repository": repository,
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d", repo, run.ID),
		},
		"repository":   repository,
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func rulesCheckRunWebhook(repo, head string, pullRequest int, action string, run map[string]any) map[string]any {
	branch, pullRequests := rulesPullRequests(repo, head, pullRequest)
	checkRun := maps.Clone(run)
	suite := map[string]any{"head_branch": branch, "head_sha": head}
	if listed, ok := run["check_suite"].(map[string]any); ok {
		suite["id"] = listed["id"]
	}
	checkRun["head_sha"], checkRun["check_suite"], checkRun["pull_requests"] = head, suite, pullRequests
	return map[string]any{
		"action":       action,
		"check_run":    checkRun,
		"repository":   rulesRepository(repo),
		"installation": map[string]any{"id": rulesInstallations[repo]},
		"sender":       map[string]any{"login": "github-actions[bot]", "type": "Bot"},
	}
}

func (l *rulesListener) postCheckRun(t *testing.T, repo, head string, pullRequest int, action string, run map[string]any) {
	t.Helper()
	l.postGitHubWebhook(t, "check_run", rulesCheckRunWebhook(repo, head, pullRequest, action, run))
}

func (l *rulesListener) postWorkflowRun(t *testing.T, repo, head string, pullRequest int, action string, run rulesWorkflowRun) {
	t.Helper()
	l.postGitHubWebhook(t, "workflow_run", rulesWorkflowRunWebhook(repo, head, pullRequest, action, run))
}

func (l *rulesListener) postCheckRuns(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	for _, run := range runs {
		action := "created"
		if run["status"] == "completed" {
			action = "completed"
		}
		l.postCheckRun(t, repo, head, number, action, run)
	}
}

func (l *rulesListener) postWorkflowRuns(t *testing.T, repo, head string, number int, attempts ...rulesWorkflowRun) {
	t.Helper()
	for _, attempt := range attempts {
		action := "completed"
		if attempt.Conclusion == "" {
			action = "in_progress"
		}
		l.postWorkflowRun(t, repo, head, number, action, attempt)
	}
}

func rulesActionsSuiteWebhooks(repo, head string, pullRequest int, runs ...map[string]any) []map[string]any {
	running := map[string]bool{}
	for _, run := range runs {
		if listed, ok := run["check_suite"].(map[string]any); ok && run["status"] != "completed" {
			running[fmt.Sprint(listed["id"])] = true
		}
	}
	var payloads []map[string]any
	for _, suite := range rulesSuitesOf(runs) {
		app, _ := suite.App.(map[string]any)
		if running[fmt.Sprint(suite.ID)] || fmt.Sprint(app["id"]) != strconv.Itoa(rulesActionsApp) {
			continue
		}
		payloads = append(payloads, rulesCheckSuiteWebhook(repo, head, pullRequest, "completed", suite))
	}
	return payloads
}

func (l *rulesListener) postCheckSuites(t *testing.T, repo, head string, number int, runs ...map[string]any) {
	t.Helper()
	for _, payload := range rulesActionsSuiteWebhooks(repo, head, number, runs...) {
		l.postGitHubWebhook(t, "check_suite", payload)
	}
}

func rulesCountedSuite(number int) rulesWorkflowRun {
	return rulesWorkflowRun{
		ID: 48800000000 + int64(number), CheckSuiteID: 131800000000 + int64(number), Path: ".github/workflows/ci.yaml",
		Event: "pull_request", RunAttempt: 1, RunStartedAt: "2026-12-03T09:00:00Z", Conclusion: "success",
	}
}

func (s *rulesServer) serveHead(t *testing.T, repo, head string, number int, runs ...map[string]any) []map[string]any {
	t.Helper()
	suite := rulesCountedSuite(number)
	listed := make([]map[string]any, len(runs))
	for index, run := range runs {
		listed[index] = run
		app, _ := run["app"].(map[string]any)
		if _, named := run["check_suite"]; named || fmt.Sprint(app["id"]) != strconv.Itoa(rulesActionsApp) {
			continue
		}
		listed[index] = maps.Clone(run)
		listed[index]["check_suite"] = map[string]any{"id": suite.CheckSuiteID}
		listed[index]["started_at"] = "2026-12-03T09:01:00Z"
	}
	s.github.setRuns(repo, head, listed...)
	s.listener.postWorkflowRuns(t, repo, head, number, suite)
	s.listener.postCheckRuns(t, repo, head, number, listed...)
	s.listener.postCheckSuites(t, repo, head, number, listed...)
	return listed
}

func rulesFixture[T any](t *testing.T, name string) []T {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "dispatch", "api", "testdata", name))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", name, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))

	decoder.UseNumber()
	var lines []T
	for {
		var line T
		err := decoder.Decode(&line)
		if errors.Is(err, io.EOF) {
			return lines
		}
		if err != nil {
			t.Fatalf("decode line %d of the fixture %s: %v", len(lines)+1, name, err)
		}
		lines = append(lines, line)
	}
}

func logOutputOnFailure(t *testing.T, label string, process *dispatchProcess) {
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the output of %s:\n%s", label, process.Output.String())
		}
	})
}

func holdBackgroundLeases(t *testing.T, databaseURL string) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to hold the background loops' leases: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	for _, name := range rulesBackgroundLeases {
		var taken bool
		if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`, advisorystore.LeaseNamespace, name).Scan(&taken); err != nil || !taken {
			t.Fatalf("take the lease %s: taken %v, %v", name, taken, err)
		}
	}
	return conn
}

type rulesCLIRun struct {
	code           int
	stdout, stderr string
}

func (r rulesCLIRun) said() string { return strings.TrimSpace(r.stdout + "\n" + r.stderr) }

func (s *rulesServer) dispatch(t *testing.T, args ...string) rulesCLIRun {
	t.Helper()
	return s.dispatchAt(t, s.process, args...)
}

func (s *rulesServer) dispatchAt(t *testing.T, process *dispatchProcess, args ...string) rulesCLIRun {
	t.Helper()
	run, err := s.runDispatch(testwait.Context(t), t.TempDir(), process, args...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("dispatch %s: exit %d:\n%s", strings.Join(args, " "), run.code, run.said())
	return run
}

func (s *rulesServer) runDispatch(ctx context.Context, home string, process *dispatchProcess, args ...string) (rulesCLIRun, error) {
	cmd := exec.CommandContext(ctx, s.bun, append([]string{s.cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"BUN_RUNTIME_TRANSPILER_CACHE_PATH=0",
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + rulesSession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if cmd.ProcessState == nil {
		return rulesCLIRun{}, fmt.Errorf("dispatch %s did not run: %w", strings.Join(args, " "), err)
	}
	return rulesCLIRun{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}, nil
}

func (s *rulesServer) sync(t *testing.T, project, commit string) {
	t.Helper()
	s.syncRepo(t, project, rulesRepo, "main", commit)
}

func (s *rulesServer) syncRepo(t *testing.T, project, repo, branch, commit string) {
	t.Helper()
	run := s.dispatch(t, "architecture-sync", "--project", project)
	if want := fmt.Sprintf("Synced %s architecture from %s@%s: commit %s", project, repo, branch, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
		t.Fatalf("dispatch architecture-sync exited %d, want 0 and %q:\n%s", run.code, want, run.said())
	}
	s.process.awaitLinesQueuedSoFar(t)
}

func (s *rulesServer) importFrom(t *testing.T, project string) {
	t.Helper()
	s.importRepo(t, project, rulesRepo, "main")
}

func (s *rulesServer) importRepo(t *testing.T, project, repo, branch string) {
	t.Helper()
	s.process.call(t, http.MethodPut, "/api/v2/projects/"+project+"/architecture-sources/"+repo, `{"branch":"`+branch+`"}`, http.StatusOK)
}

type rulesResult struct {
	ID              string `json:"id"`
	IssueKey        string `json:"issue_key"`
	Verdict         string `json:"verdict"`
	NegativeControl string `json:"negative_control"`
	Actor           struct {
		Kind string `json:"kind"`
		ID   string `json:"id"`
	} `json:"actor"`
}

type rulesCheck struct {
	BlockID    string         `json:"block_id"`
	Repo       *string        `json:"repo"`
	CI         *model.CheckCI `json:"ci"`
	Results    []rulesResult  `json:"results"`
	PassStands struct {
		Subjects []model.PassStandsSubject `json:"subjects"`
	} `json:"pass_stands"`
}

type rulesCheckState struct {
	Answer, Reason, CICase string
	Roles                  []string
}

func (s rulesCheckState) equal(other rulesCheckState) bool {
	sorted := func(roles []string) []string { return slices.Sorted(slices.Values(roles)) }
	return s.Answer == other.Answer && s.Reason == other.Reason && s.CICase == other.CICase &&
		slices.Equal(sorted(s.Roles), sorted(other.Roles))
}

func rulesSubjectState(check rulesCheck, head string) (rulesCheckState, bool) {
	for _, subject := range check.PassStands.Subjects {
		if subject.Basis.Commit != head {
			continue
		}
		state := rulesCheckState{Answer: subject.Answer, Reason: subject.Reason, Roles: subject.Roles}
		if subject.CI != nil {
			state.CICase = subject.CI.Case
		}
		return state, true
	}
	return rulesCheckState{}, false
}

func (s *rulesServer) storedState(t *testing.T, issue, repo, head, check string) (rulesCheckState, bool) {
	t.Helper()
	var state rulesCheckState
	err := s.database.Pool.QueryRow(t.Context(), `select state, reason, ci_case, roles from check_states
		where issue_key = $1 and lower(repo) = lower($2) and head_sha = $3 and check_block_id = $4`,
		issue, repo, head, check).Scan(&state.Answer, &state.Reason, &state.CICase, &state.Roles)
	if errors.Is(err, pgx.ErrNoRows) {
		return rulesCheckState{}, false
	}
	if err != nil {
		t.Fatalf("read the stored state of %s of %s at %s: %v", check, issue, head, err)
	}
	return state, true
}

type rulesStateWant struct {
	Issue, Repo, Head, Check string
	Want                     rulesCheckState
}

func (s *rulesServer) requireStoredStates(t *testing.T, wants ...rulesStateWant) {
	t.Helper()
	unmet := testwait.Until(t, "the check states settler to store each state the test wants", func() ([]string, bool) {
		var unmet []string
		for _, want := range wants {
			stored, found := s.storedState(t, want.Issue, want.Repo, want.Head, want.Check)
			if !found || !stored.equal(want.Want) {
				unmet = append(unmet, fmt.Sprintf("%s of %s at %s: stored %+v (found %t), want %+v", want.Check, want.Issue, want.Head, stored, found, want.Want))
			}
		}
		return unmet, len(unmet) == 0
	})
	for _, line := range unmet {
		t.Errorf("the stored state of %s", line)
	}
}

func rulesReadWant(t *testing.T, issue, repo, head string, read rulesCheck) rulesStateWant {
	t.Helper()
	state, found := rulesSubjectState(read, head)
	if !found {
		t.Errorf("check %s of %s names no pass_stands subject at %s: %+v", read.BlockID, issue, head, read.PassStands.Subjects)
	}
	return rulesStateWant{Issue: issue, Repo: repo, Head: head, Check: read.BlockID, Want: state}
}

func (s *rulesServer) requireStoredAsRead(t *testing.T, issue, repo, head, check string) {
	t.Helper()
	s.requireStoredStates(t, rulesReadWant(t, issue, repo, head, s.results(t, issue, check, "")))
}

func rulesChecks(t *testing.T, body, list, id string) rulesCheck {
	t.Helper()
	var answer map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		t.Fatalf("decode the results answer: %v:\n%s", err, body)
	}
	var checks []rulesCheck
	if err := json.Unmarshal(answer[list], &checks); err != nil {
		t.Fatalf("decode the %s of the results answer: %v:\n%s", list, err, body)
	}
	for _, check := range checks {
		if check.BlockID == id {
			return check
		}
	}
	t.Fatalf("the results answer holds no check %s:\n%s", id, body)
	return rulesCheck{}
}

func (s *rulesServer) results(t *testing.T, issue, id, at string) rulesCheck {
	t.Helper()
	args := []string{"results", "--issue", issue, "--json"}
	if at != "" {
		args = append(args, "--at", at)
	}
	run := s.dispatch(t, args...)
	if run.code != 0 {
		t.Fatalf("dispatch %s exited %d:\n%s", strings.Join(args, " "), run.code, run.said())
	}
	return rulesChecks(t, run.stdout, "checks", id)
}

func (s *rulesServer) storedResults(t *testing.T, issue, id string) rulesCheck {
	t.Helper()
	return rulesChecks(t, string(s.process.call(t, http.MethodGet, "/api/v1/issues/"+issue+"/results", "", http.StatusOK)), "checks", id)
}

func (s *rulesServer) project(t *testing.T, key, repo string) {
	t.Helper()
	s.process.createProject(t, key, "Results rules "+key)
	if repo != "" {
		s.process.call(t, http.MethodPatch, "/api/v2/projects/"+key, encodedBody(t, map[string]string{"default_repository": repo}), http.StatusOK)
	}
}

func (s *rulesServer) issue(t *testing.T, project, title, repo, verification string) string {
	t.Helper()
	return s.issueUnder(t, project, title, repo, "", verification)
}

func (s *rulesServer) issueUnder(t *testing.T, project, title, repo, parent, verification string) string {
	t.Helper()
	fields := map[string]any{"project": project, "title": title, "spec": "A spec of " + title + ".\n", "force": true}
	if repo != "" {
		fields["repo"] = repo
	}
	if parent != "" {
		fields["parent"] = parent
	}
	var created struct {
		Key string `json:"key"`
	}
	answer := s.process.call(t, http.MethodPost, "/api/v1/issues", encodedBody(t, fields), http.StatusCreated)
	if err := json.Unmarshal(answer, &created); err != nil || created.Key == "" {
		t.Fatalf("create issue %q: %v: %s", title, err, answer)
	}
	if id := rulesInstallations[repo]; id != 0 {
		if _, err := s.database.Pool.Exec(t.Context(), `insert into project_repository_ids (project, repo, repository_id)
			values ($1, lower($2), $3) on conflict (project, repo) do nothing`, project, repo, id); err != nil {
			t.Fatalf("record GitHub's id of %s for %s: %v", repo, project, err)
		}
	}
	s.process.call(t, http.MethodPost, "/api/v1/issues/"+created.Key+"/artifacts",
		encodedBody(t, map[string]string{"name": "verification.md", "content": verification}), http.StatusCreated)
	return created.Key
}

func rulesCheckBlock(id, attributes, words string) string {
	return fmt.Sprintf(":::check{#%s %snegative_control=%q}\n%s\n:::\n\n", id, attributes, rulesNegativeControl, words)
}

func (s *rulesServer) openPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	s.openPullRequestAt(t, issue, repo, number, head, time.Now())
}

func (s *rulesServer) openPullRequestAt(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time) {
	t.Helper()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{"action": "opened", "merged": "false", "state": "open"})
	s.waitForHead(t, issue, repo, number, head, "open", updatedAt)
}

func (s *rulesServer) mergedPullRequest(t *testing.T, issue, repo string, number int, head string) {
	t.Helper()
	updatedAt := time.Now()
	s.publishPullRequest(t, issue, repo, number, head, updatedAt, map[string]string{
		"action": "closed", "merged": "true", "state": "closed", "merge_commit_sha": rulesObjectID("merge of " + head),
	})
	s.waitForHead(t, issue, repo, number, head, "merged", updatedAt)
}

func (s *rulesServer) publishPullRequest(t *testing.T, issue, repo string, number int, head string, updatedAt time.Time, fields map[string]string) {
	t.Helper()
	testwait.Eventually(t, "Dispatch's delivery intake to hold its durable", func() bool {
		info, err := s.publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	owner, name, _ := strings.Cut(repo, "/")
	payload := map[string]string{
		"kind": "pr", "repo": repo,
		"pull_repository_id": strconv.FormatInt(rulesInstallations[repo], 10), "pull_request_id": strconv.Itoa(number),
		"number": strconv.Itoa(number), "title": issue + " the results rules e2e run", "body": "",
		"head_ref": "legion/" + strings.ToLower(issue), "head_repo": repo, "head_sha": head, "base_ref": "main",
		"url": fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), "updated_at": updatedAt.UTC().Format(time.RFC3339),
	}
	maps.Copy(payload, fields)
	publishGitHubEvent(t, s.publisher, contracts.GithubResourceSubject(owner, name, "pr", strconv.Itoa(number)), payload)
}

func (s *rulesServer) waitForHead(t *testing.T, issue, repo string, number int, head, state string, eventAt time.Time) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the %s head row of %s#%d at %s, attributed to %s", state, repo, number, head, issue), func() bool {
		var held bool
		err := s.database.Pool.QueryRow(t.Context(),
			`select exists (select 1 from pull_request_heads where repo = $1 and number = $2 and issue_key = $3 and state = $4
				and head_sha = $5 and event_at = $6)`,
			repo, number, issue, state, head, eventAt.UTC().Truncate(time.Second)).Scan(&held)
		return err == nil && held
	})
}

func requireCI(t *testing.T, check rulesCheck, state, ciCase, commit, result string) {
	t.Helper()
	if check.CI == nil {
		t.Fatalf("check %s carries no ci member, want %s (%s) at %s", check.BlockID, state, ciCase, commit)
	}
	t.Logf("check %s: ci %s (%s) at %s, result %q: %s", check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, check.CI.Detail)
	if check.CI.State != state || check.CI.Case != ciCase || check.CI.Commit != commit || check.CI.Result != result {
		t.Errorf("check %s reads ci %s (%s) at %s with result %q, want %s (%s) at %s with result %q",
			check.BlockID, check.CI.State, check.CI.Case, check.CI.Commit, check.CI.Result, state, ciCase, commit, result)
	}
}

func requireDetail(t *testing.T, check rulesCheck, parts ...string) {
	t.Helper()
	if check.CI == nil {
		return
	}
	for _, part := range parts {
		if !strings.Contains(check.CI.Detail, part) {
			t.Errorf("check %s's detail %q does not name %q", check.BlockID, check.CI.Detail, part)
		}
	}
}

func requireDerived(t *testing.T, check rulesCheck, id, verdict, app string) {
	t.Helper()
	for _, result := range check.Results {
		if result.ID != id {
			continue
		}
		if result.Verdict != verdict || result.Actor.ID != app {
			t.Errorf("check %s's result %s is a %s by %s %s, want a %s by %s", check.BlockID, id, result.Verdict,
				result.Actor.Kind, result.Actor.ID, verdict, app)
		}
		return
	}
	t.Errorf("check %s holds %+v, want among them the result %s", check.BlockID, check.Results, id)
}

type rulesResultRoute struct {
	name, path string
	took       int
}

var rulesResultRoutes = []rulesResultRoute{
	{"v1 POST results", "/api/v1/issues/%s/results", http.StatusCreated},
	{"v2 POST results", "/api/v2/issues/%s/results", http.StatusCreated},
	{"v1 POST results dry-run", "/api/v1/issues/%s/results/dry-run", http.StatusOK},
	{"v2 POST results dry-run", "/api/v2/issues/%s/results/dry-run", http.StatusOK},
}

func (s *rulesServer) postResult(t *testing.T, route rulesResultRoute, issue, check, verdict, commit string, control *string) httpAnswer {
	t.Helper()
	body := map[string]any{"check": check, "verdict": verdict, "commit": commit}
	if control != nil {
		body["negative_control"] = *control
	}
	return s.process.send(t, http.MethodPost, fmt.Sprintf(route.path, issue), encodedBody(t, body), asUser(dispatchTestLogin))
}

func requireRefusal(t *testing.T, answer httpAnswer, status int, code string) {
	t.Helper()
	if answer.status != status || answer.code() != code {
		t.Errorf("the answer is %d %s, want %d %s: %s", answer.status, answer.code(), status, code, answer.body)
	}
}

// The check c-pass-control-surface: each writer of a role's result refuses a pass whose
// negative_control is absent, empty or spaces alone, 400 NEGATIVE_CONTROL_REQUIRED, whatever the
// check's when, after UNKNOWN_CHECK, and on a closed issue after ISSUE_CLOSED for a before_merge
// check; it takes a fail with no control and a pass with one; and dispatch result meets the same
// refusal with and without --dry-run. The issues' project names no repository, so a record asks
// GitHub nothing about the commit (readResultRequest).
func TestResultsRulesRefuseAPassWithNoNegativeControl(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRN", "")
	checks := []struct{ id, attributes, when string }{
		{"c-before", `when="before_merge" `, "before_merge"},
		{"c-after", `when="after_merge" `, "after_merge"},
		{"c-default", `when="default_branch" `, "default_branch"},
		{"c-none", "", "no when"},
	}
	var verification strings.Builder
	for _, check := range checks {
		verification.WriteString(rulesCheckBlock(check.id, check.attributes, "The server builds at the head."))
	}
	open := server.issue(t, "RRN", "A pass names its negative control", "", verification.String())
	closed := server.issue(t, "RRN", "A closed issue refuses a pass with no control", "", verification.String())
	server.process.call(t, http.MethodPatch, "/api/v1/issues/"+closed, `{"status":"done"}`, http.StatusOK)
	const commit = "7388000000000000000000000000000000000001"
	empty, spaces, control := "", "   ", rulesNegativeControl
	noControls := []struct {
		name    string
		control *string
	}{{"absent", nil}, {"empty", &empty}, {"spaces alone", &spaces}}

	requireNoResults := func(t *testing.T, issue, id string) {
		t.Helper()
		if check := server.storedResults(t, issue, id); len(check.Results) != 0 {
			t.Errorf("check %s of %s holds %+v after the refused call, want no result", id, issue, check.Results)
		}
	}

	for _, route := range rulesResultRoutes {
		for _, check := range checks {
			for _, missing := range noControls {
				t.Run(fmt.Sprintf("%s refuses a pass of the %s check whose negative_control is %s with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when, missing.name), func(t *testing.T) {
					requireRefusal(t, server.postResult(t, route, open, check.id, "pass", commit, missing.control), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
					if route.took == http.StatusCreated {
						requireNoResults(t, open, check.id)
					}
				})
			}
		}
	}

	for _, route := range rulesResultRoutes {
		t.Run(route.name+" answers a pass with no negative_control of an unknown check 400 UNKNOWN_CHECK", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, open, "c-missing", "pass", commit, nil), http.StatusBadRequest, "UNKNOWN_CHECK")
		})
	}

	for _, route := range rulesResultRoutes[:2] {
		t.Run(route.name+" on a closed issue answers a pass with no negative_control of the before_merge check 409 ISSUE_CLOSED", func(t *testing.T) {
			requireRefusal(t, server.postResult(t, route, closed, "c-before", "pass", commit, nil), http.StatusConflict, "ISSUE_CLOSED")
			requireNoResults(t, closed, "c-before")
		})
		for _, check := range checks[1:3] {
			t.Run(fmt.Sprintf("%s on a closed issue refuses a pass of the %s check with no negative_control with 400 NEGATIVE_CONTROL_REQUIRED", route.name, check.when), func(t *testing.T) {
				requireRefusal(t, server.postResult(t, route, closed, check.id, "pass", commit, nil), http.StatusBadRequest, "NEGATIVE_CONTROL_REQUIRED")
				requireNoResults(t, closed, check.id)
			})
		}
	}

	for _, check := range checks {
		pass := []string{"result", "--issue", open, "--check", check.id, "--verdict", "pass", "--commit", commit}
		for _, dryRun := range []bool{false, true} {
			args, with := pass, ""
			if dryRun {
				args, with = slices.Concat(pass, []string{"--dry-run"}), " and --dry-run"
			}
			t.Run(fmt.Sprintf("dispatch result --verdict pass of the %s check with no --negative-control%s is refused NEGATIVE_CONTROL_REQUIRED", check.when, with), func(t *testing.T) {
				run := server.dispatch(t, args...)
				if run.code == 0 || !strings.Contains(run.said(), "NEGATIVE_CONTROL_REQUIRED") {
					t.Errorf("dispatch %s exited %d, want a refusal naming NEGATIVE_CONTROL_REQUIRED:\n%s", strings.Join(args, " "), run.code, run.said())
				}
				if !dryRun {
					requireNoResults(t, open, check.id)
				}
			})
		}
	}

	for _, route := range rulesResultRoutes {
		for _, check := range checks {
			for _, row := range []struct {
				verdict string
				control *string
				what    string
			}{{"fail", nil, "a fail with no negative_control"}, {"pass", &control, "a pass with a negative_control"}} {
				t.Run(fmt.Sprintf("%s takes %s of the %s check", route.name, row.what, check.when), func(t *testing.T) {
					answer := server.postResult(t, route, open, check.id, row.verdict, commit, row.control)
					if answer.status != route.took {
						t.Fatalf("the answer is %d %s, want %d: %s", answer.status, answer.code(), route.took, answer.body)
					}
					if route.took != http.StatusCreated {
						return
					}
					var recorded struct {
						Result rulesResult `json:"result"`
					}
					if err := json.Unmarshal(answer.body, &recorded); err != nil {
						t.Fatalf("decode the record's answer: %v: %s", err, answer.body)
					}
					want := ""
					if row.control != nil {
						want = *row.control
					}
					if recorded.Result.Verdict != row.verdict || recorded.Result.NegativeControl != want {
						t.Errorf("the record holds a %s with negative_control %q, want a %s with %q", recorded.Result.Verdict, recorded.Result.NegativeControl, row.verdict, want)
					}
				})
			}
		}
	}

	t.Run("dispatch result --verdict pass of the after_merge check with --negative-control is recorded", func(t *testing.T) {
		run := server.dispatch(t, "result", "--issue", open, "--check", "c-after", "--verdict", "pass", "--commit", commit, "--negative-control", rulesNegativeControl)
		if want := fmt.Sprintf("Recorded pass for check c-after of %s at %s", open, commit); run.code != 0 || !strings.Contains(run.stdout, want) {
			t.Fatalf("dispatch result with --negative-control exited %d, want 0 and %q:\n%s", run.code, want, run.said())
		}
		held := server.storedResults(t, open, "c-after").Results
		if !slices.ContainsFunc(held, func(result rulesResult) bool {
			return result.Verdict == "pass" && result.NegativeControl == rulesNegativeControl && result.Actor.ID == rulesSession
		}) {
			t.Errorf("check c-after holds %+v, want among them the session's pass naming the negative control %q", held, rulesNegativeControl)
		}
	})
}

// The check c-ci-app-surface: at a head where the only run named as a check's ci_check is another
// App's, dispatch results reads the check absent, naming that App, and once GitHub Actions' run of
// that name is there too, though its id is the lower, it reads the pass that run derives. Once the
// repository's CI checks map names App 57789 for CodeQL in apps, that App's run proves the check
// of CodeQL and GitHub Actions' run of the name does not; once the map names another App in
// app_id, that App's run decides each other name. Each head is the head of the one pull request of
// an issue of its own, and its runs reach the listener's record as GitHub's webhooks deliver them
// (serveHead), so the stored check state of each row reads as dispatch results reads it. The
// branch first points at a commit whose map names no App, so an import at any moment before the
// first sync changes no step's answer.
func TestResultsRulesCountOnlyTheCIAppsRun(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		job     = "build / test"
		codeQL  = "CodeQL"
		noApps  = "7388000000000000000000000000000000000a01"
		apps    = "7388000000000000000000000000000000000a02"
		ownCIID = "7388000000000000000000000000000000000a03"
	)
	server.github.setMain(noApps, "app_id: 15368\n")
	server.project(t, "RRA", rulesRepo)
	server.importFrom(t, "RRA")
	checks := rulesCheckBlock("c-build", fmt.Sprintf("ci_check=%q ", job), "The build job passes at the head.") +
		rulesCheckBlock("c-codeql", fmt.Sprintf("ci_check=%q ", codeQL), "CodeQL finds nothing at the head.")
	actionsBuild := rulesCheckRun(2101, job, "success", rulesActionsApp, rulesActionsAppSlug)
	otherBuild := rulesCheckRun(2102, job, "success", rulesOtherApp, rulesOtherAppSlug)
	codeQLRun := rulesCheckRun(2103, codeQL, "success", rulesOtherApp, rulesOtherAppSlug)
	actionsCodeQL := rulesCheckRun(2104, codeQL, "failure", rulesActionsApp, rulesActionsAppSlug)
	ownCIBuild := rulesCheckRun(2105, job, "failure", rulesOwnCIApp, rulesOwnCIAppSlug)

	open := func(t *testing.T, number int, title string, runs ...map[string]any) (string, string) {
		t.Helper()
		head := fmt.Sprintf("7388%036d", number)
		issue := server.issue(t, "RRA", title, "", checks)
		server.openPullRequest(t, issue, rulesRepo, number, head)
		server.serveHead(t, rulesRepo, head, number, runs...)
		return issue, head
	}

	read := func(t *testing.T, issue, head, check string) rulesCheck {
		t.Helper()
		read := server.results(t, issue, check, "")
		server.requireStoredStates(t, rulesReadWant(t, issue, rulesRepo, head, read))
		return read
	}
	var key, head string

	t.Run("dispatch results and the stored state read the check absent, naming the App, where only another App's run carries its name", func(t *testing.T) {
		key, head = open(t, 21, "A check CI proves counts only its CI App's run", otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "no_result", "absent", head, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesOtherApp, rulesOtherAppSlug))
		if len(check.Results) != 0 {
			t.Errorf("check c-build holds %d results, want none", len(check.Results))
		}
	})

	t.Run("dispatch results and the stored state read the check a pass where GitHub Actions' run carries its name", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild)
		check := read(t, key, head, "c-build")
		requireCI(t, check, "pass", "success", head, "ci-run:2101")
		requireDerived(t, check, "ci-run:2101", "pass", rulesActionsAppSlug)
	})

	t.Run("dispatch results and the stored state read CodeQL's check from GitHub Actions' run while the map names no App for it", func(t *testing.T) {
		server.serveHead(t, rulesRepo, head, 21, actionsBuild, otherBuild, codeQLRun, actionsCodeQL)
		requireCI(t, read(t, key, head, "c-codeql"), "fail", "failure", head, "ci-run:2104")
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 57789 for CodeQL", func(t *testing.T) {
		server.github.setMain(apps, fmt.Sprintf("app_id: 15368\napps:\n  %s: %d\n", codeQL, rulesOtherApp))
		server.sync(t, "RRA", apps)
	})

	t.Run("dispatch results and the stored state read CodeQL's check a pass from App 57789's run, not GitHub Actions' fail", func(t *testing.T) {
		check := read(t, key, head, "c-codeql")
		requireCI(t, check, "pass", "success", head, "ci-run:2103")
		requireDerived(t, check, "ci-run:2103", "pass", rulesOtherAppSlug)
		requireCI(t, read(t, key, head, "c-build"), "pass", "success", head, "ci-run:2101")
	})

	t.Run("dispatch results and the stored state read CodeQL's check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 22, "Only GitHub Actions' run of CodeQL", actionsBuild, actionsCodeQL)
		check := read(t, issue, actionsOnly, "c-codeql")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
	})

	t.Run("dispatch architecture-sync imports the commit whose map names App 99999 in app_id", func(t *testing.T) {
		server.github.setMain(ownCIID, fmt.Sprintf("app_id: %d\napps:\n  %s: %d\n", rulesOwnCIApp, codeQL, rulesOtherApp))
		server.sync(t, "RRA", ownCIID)
	})

	t.Run("dispatch results and the stored state read the build check from App 99999's run, not GitHub Actions'", func(t *testing.T) {
		issue, ownCI := open(t, 23, "A run of the CI App app_id names", actionsBuild, ownCIBuild)
		check := read(t, issue, ownCI, "c-build")
		requireCI(t, check, "fail", "failure", ownCI, "ci-run:2105")
		requireDerived(t, check, "ci-run:2105", "fail", rulesOwnCIAppSlug)
	})

	t.Run("dispatch results and the stored state read the build check absent, naming GitHub Actions, where only GitHub Actions' run carries its name", func(t *testing.T) {
		issue, actionsOnly := open(t, 24, "Only GitHub Actions' run of the build", actionsBuild)
		check := read(t, issue, actionsOnly, "c-build")
		requireCI(t, check, "no_result", "absent", actionsOnly, "")
		requireDetail(t, check, fmt.Sprintf("App %d (%s)", rulesActionsApp, rulesActionsAppSlug))
	})
}

// The check c-name-map-surface: CI renamed the job a check's ci_check names and split it in two,
// and the repository's .dispatch/ci-checks.yaml maps the old name to the two new ones. The old head
// of the issue's first pull request holds the old job's run beside runs of the new names, one of
// which failed, so it reads the old job's run, before and after the map. At the new head, which
// holds runs of the new names alone, dispatch results reads the check absent while the map
// Dispatch holds names no new job for it; after dispatch architecture-sync imports the commit whose
// file names them, it reads a pass through the map, and a fail once a re-run of one mapped job
// fails. At a head where only one new name has a run, it reads absent, naming the missing name, and
// at a head with a run of neither, naming both; those heads read absent with or without the map.
// At a head whose one run of a new name failed, the check reads absent before the import and a fail
// through the map after it. Each head's runs reach the listener's record as GitHub's webhooks
// deliver them (serveHead), so the stored check state of each row reads as dispatch results reads
// it, and the import of the map, which brings no new CI, moves the stored state of the new head and
// of the failed head to the map's answer. The branch first points at a commit whose file names no
// new job, so an import at any moment before the sync reads that commit and changes no step's
// answer.
func TestResultsRulesResolveARenamedJobThroughTheMap(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	const (
		oldJob   = "test / test"
		unitJob  = "go / unit"
		raceJob  = "go / race"
		before   = "7388000000000000000000000000000000000c01"
		mapped   = "7388000000000000000000000000000000000c02"
		oldHead  = "7388000000000000000000000000000000000031"
		newHead  = "7388000000000000000000000000000000000032"
		bare     = "7388000000000000000000000000000000000033"
		unitHead = "7388000000000000000000000000000000000034"
		failHead = "7388000000000000000000000000000000000035"
	)
	server.github.setMain(before, "app_id: 15368\n")
	server.project(t, "RRM", rulesRepo)
	server.importFrom(t, "RRM")
	key := server.issue(t, "RRM", "A renamed job resolves through the map", "",
		rulesCheckBlock("c-test", fmt.Sprintf("ci_check=%q ", oldJob), "The test job passes at the head."))
	server.openPullRequest(t, key, rulesRepo, 31, oldHead)
	server.openPullRequest(t, key, rulesRepo, 32, newHead)
	server.openPullRequest(t, key, rulesRepo, 33, bare)
	server.openPullRequest(t, key, rulesRepo, 34, unitHead)
	server.openPullRequest(t, key, rulesRepo, 35, failHead)
	server.serveHead(t, rulesRepo, oldHead, 31, rulesCheckRun(3101, oldJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3102, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3103, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug))
	newRuns := server.serveHead(t, rulesRepo, newHead, 32, rulesCheckRun(3201, unitJob, "success", rulesActionsApp, rulesActionsAppSlug),
		rulesCheckRun(3202, raceJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, bare, 33, rulesCheckRun(3301, "lint / lint", "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, unitHead, 34, rulesCheckRun(3401, unitJob, "success", rulesActionsApp, rulesActionsAppSlug))
	server.serveHead(t, rulesRepo, failHead, 35, rulesCheckRun(3501, unitJob, "failure", rulesActionsApp, rulesActionsAppSlug))

	t.Run("dispatch results --at the old head reads the old job's run there before the map, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", newHead), "no_result", "absent", newHead, "")
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check absent while the map names no new job, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", failHead), "no_result", "absent", failHead, "")
		server.requireStoredStates(t, rulesStateWant{Issue: key, Repo: rulesRepo, Head: failHead, Check: "c-test",
			Want: rulesCheckState{Answer: "no", Reason: "no_result", CICase: "absent"}})
	})

	records := ciStateBucket(t, server.natsURL)
	for number, head := range map[int]string{31: oldHead, 32: newHead, 33: bare, 34: unitHead, 35: failHead} {
		server.attemptsSettled(t, records, key, number, head)
	}

	t.Run("dispatch architecture-sync imports the commit whose .dispatch/ci-checks.yaml maps the old job to the new ones", func(t *testing.T) {
		server.github.setMain(mapped, fmt.Sprintf("app_id: 15368\nchecks:\n  %s:\n    - %s\n    - %s\n", oldJob, unitJob, raceJob))
		server.sync(t, "RRM", mapped)
		imported := server.process.linesMatching(logLine("dispatch: imported the CI checks map", "repo", rulesRepo, "commit", mapped))
		t.Logf("the process's lines of the import:\n%s", rawLines(imported))
		if len(imported) == 0 {
			t.Errorf("the process logged no line of importing the CI checks map of %s at %s", rulesRepo, mapped)
		}
	})

	t.Run("dispatch results --at the head whose one run of a new name failed reads the check a fail through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", failHead)
		requireCI(t, check, "fail", "failure", failHead, "ci-run:3501")
		requireDerived(t, check, "ci-run:3501", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, failHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the renamed job's check a pass through the map, and the stored state moves to it with no new CI", func(t *testing.T) {
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "pass", "success", newHead, "ci-run:3201+3202")
		requireDerived(t, check, "ci-run:3201+3202", "pass", rulesActionsAppSlug)
		if check.CI != nil && check.CI.Run != oldJob {
			t.Errorf("check c-test's ci names the run %q, want the old job %q", check.CI.Run, oldJob)
		}
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at the old head reads the old job's run there after the map, not the mapped runs' fail, as the stored state does", func(t *testing.T) {
		requireCI(t, server.results(t, key, "c-test", oldHead), "pass", "success", oldHead, "ci-run:3101")
		server.requireStoredAsRead(t, key, rulesRepo, oldHead, "c-test")
	})

	t.Run("dispatch results --at the new head reads the check a fail once a re-run of one mapped job fails, as the stored state does", func(t *testing.T) {
		rerun := rulesCountedSuite(32)
		rerun.RunAttempt, rerun.RunStartedAt, rerun.Conclusion = 2, "2026-12-03T10:30:00Z", "failure"
		failed := rulesCheckRun(3203, raceJob, "failure", rulesActionsApp, rulesActionsAppSlug)
		failed["check_suite"] = map[string]any{"id": rerun.CheckSuiteID}
		failed["started_at"], failed["completed_at"] = "2026-12-03T10:31:00Z", "2026-12-03T10:40:00Z"
		server.listener.postWorkflowRuns(t, rulesRepo, newHead, 32, rerun)
		server.serveHead(t, rulesRepo, newHead, 32, append(newRuns, failed)...)
		check := server.results(t, key, "c-test", newHead)
		requireCI(t, check, "fail", "failure", newHead, "ci-run:3201+3203")
		requireDerived(t, check, "ci-run:3201+3203", "fail", rulesActionsAppSlug)
		server.requireStoredAsRead(t, key, rulesRepo, newHead, "c-test")
	})

	t.Run("dispatch results --at a head where only go / unit has a run reads the check absent, naming go / race, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", unitHead)
		requireCI(t, check, "no_result", "absent", unitHead, "")
		requireDetail(t, check, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, unitHead, "c-test")
	})

	t.Run("dispatch results --at a head with no run of either mapped name reads the check absent, naming both, as the stored state does", func(t *testing.T) {
		check := server.results(t, key, "c-test", bare)
		requireCI(t, check, "no_result", "absent", bare, "")
		requireDetail(t, check, unitJob, raceJob)
		server.requireStoredAsRead(t, key, rulesRepo, bare, "c-test")
	})
}

// The check c-owner-repo-surface: GET /api/v1/issues/{key}/results, which dispatch api reads, and
// GET /api/v2/issues/{key}/checks answer repo on each check, the repository its own issue resolves
// to. The project's default repository is acme/widgets. The parent names none, so its check k1
// carries the project's default; the child names acme/gadgets, which differs from it, and its check
// c1 carries that; the grandchild names none under the child, so its check g1 carries the child's.
// The child records a pass against the parent's k1, and k1 still carries the parent's repository.
// An issue of a project with no default repository resolves to none, and its check carries no
// repo. A read of the parent's results at a cut leaves repo out. The child records at the head of a
// pull request attributed to the parent, so the record asks GitHub nothing about the commit
// (refuseUnknownCommit).
func TestResultsRulesNameEachChecksRepository(t *testing.T) {
	t.Parallel()
	server := startRulesServer(t)
	server.project(t, "RRR", rulesRepo)
	server.project(t, "RRU", "")
	parent := server.issue(t, "RRR", "The parent names no repository", "",
		rulesCheckBlock("k1", "", "The parent's work holds."))
	child := server.issueUnder(t, "RRR", "The child names a repository of its own", rulesOwnRepo, parent,
		rulesCheckBlock("c1", "", "The child's work holds."))
	grandchild := server.issueUnder(t, "RRR", "The grandchild names none", "", child,
		rulesCheckBlock("g1", "", "The grandchild's work holds."))
	unresolved := server.issue(t, "RRU", "An issue in no repository", "",
		rulesCheckBlock("n1", "", "Work in no repository holds."))
	const head = "7388000000000000000000000000000000000071"
	server.openPullRequest(t, parent, rulesRepo, 71, head)
	recorded := server.dispatch(t, "result", "--issue", child, "--check", "k1", "--verdict", "pass", "--commit", head, "--negative-control", rulesNegativeControl)
	if recorded.code != 0 {
		t.Fatalf("the child's record of a pass of the parent's k1 exited %d:\n%s", recorded.code, recorded.said())
	}
	rows := []struct {
		issue, check, repo, why string
	}{
		{parent, "k1", rulesRepo, "the project's default repository, not " + rulesOwnRepo + " of the child that recorded its pass"},
		{child, "c1", rulesOwnRepo, "the child's own repository, which differs from the project's default"},
		{grandchild, "g1", rulesOwnRepo, "the child's repository, which the grandchild takes from its parent"},
		{unresolved, "n1", "", "no repository, since its issue resolves to none"},
	}
	reads := []struct {
		name string
		read func(t *testing.T, issue, check string) rulesCheck
	}{
		{"dispatch api reads GET /api/v1/issues/{key}/results", func(t *testing.T, issue, check string) rulesCheck {
			run := server.dispatch(t, "api", "--path", "/api/v1/issues/"+issue+"/results")
			if run.code != 0 {
				t.Fatalf("dispatch api exited %d:\n%s", run.code, run.said())
			}
			return rulesChecks(t, run.stdout, "checks", check)
		}},
		{"GET /api/v2/issues/{key}/checks", func(t *testing.T, issue, check string) rulesCheck {
			return rulesChecks(t, string(server.process.call(t, http.MethodGet, "/api/v2/issues/"+issue+"/checks", "", http.StatusOK)), "items", check)
		}},
	}

	for _, read := range reads {
		for _, row := range rows {
			t.Run(fmt.Sprintf("%s with check %s of %s carrying %s", read.name, row.check, row.issue, row.why), func(t *testing.T) {
				check := read.read(t, row.issue, row.check)
				switch {
				case row.repo == "" && check.Repo != nil:
					t.Errorf("check %s of %s carries repo %s, want none", row.check, row.issue, *check.Repo)
				case row.repo == "":
				case check.Repo == nil:
					t.Errorf("check %s of %s carries no repo, want %s", row.check, row.issue, row.repo)
				case *check.Repo != row.repo:
					t.Errorf("check %s of %s carries repo %s, want %s", row.check, row.issue, *check.Repo, row.repo)
				}
				if row.check == "k1" && !slices.ContainsFunc(check.Results, func(result rulesResult) bool { return result.IssueKey == child }) {
					t.Errorf("the parent's k1 holds %+v, want among them the pass the child %s recorded", check.Results, child)
				}
			})
		}
	}

	t.Run("dispatch results --as-of a cut after the writes reads the parent's k1 with no repo", func(t *testing.T) {
		var now time.Time
		if err := server.database.Pool.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
			t.Fatalf("read the database's time: %v", err)
		}
		run := server.dispatch(t, "results", "--issue", parent, "--as-of", asof.CutAt(now).String(), "--json")
		if run.code != 0 {
			t.Fatalf("dispatch results --as-of exited %d:\n%s", run.code, run.said())
		}
		if check := rulesChecks(t, run.stdout, "checks", "k1"); check.Repo != nil {
			t.Errorf("check k1 of %s carries repo %s at the cut, want it left out", parent, *check.Repo)
		}
	})
}
