package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	windowOffOwner                     = "acme"
	windowOffName                      = "window"
	windowOffRepo                      = windowOffOwner + "/" + windowOffName
	windowOffRepoPath                  = "/repos/" + windowOffRepo
	windowOffHead                      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	windowOffBase                      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	windowOffDeliveryReconcileInterval = 5 * time.Second
	windowOffQueueRead                 = "POST /graphql (merge queue)"
)

func TestWindowWithNoRepositoryPostsNothing(t *testing.T) {
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatal("the merge window test needs its declared database")
	}
	t.Parallel()
	t.Run("repository_named", func(t *testing.T) {
		t.Parallel()
		process, github := startWindowOffRun(t, true)
		rules := "GET " + windowOffRepoPath + "/rules/branches/main"
		post := "POST " + windowOffRepoPath + "/check-runs (" + checknames.MergeWindowCheck + ")"
		testwait.Until(t, "the named repository's queue read, rules read and posted check", func() (withOutput[[]string], bool) {
			got := github.repositoryRequests()
			return readWith(got, process.Output), slices.Contains(got, windowOffQueueRead) && slices.Contains(got, rules) && slices.Contains(got, post)
		})
		if evaluator, reconcile := windowLoops(t, process); !evaluator || !reconcile {
			t.Fatalf("with %s named, merge-window evaluator running = %t, reconcile running = %t; want both", windowOffRepo, evaluator, reconcile)
		}
	})
	t.Run("no_repository_named", func(t *testing.T) {
		t.Parallel()
		process, github := startWindowOffRun(t, false)
		if evaluator, reconcile := windowLoops(t, process); evaluator || reconcile {
			t.Fatalf("with %s configured for the project but not for the merge window, evaluator running = %t, reconcile running = %t; want neither", windowOffRepo, evaluator, reconcile)
		}
		process.Terminate(t)
		process.WaitExit(t, "the server to finish processing with the merge window off")
		want := []string{
			"GET /repos/acme/window/installation",
			"POST /app/installations/1/access_tokens",
			"GET /repos/acme/window",
		}
		if got := github.repositoryRequests(); !slices.Equal(got, want) {
			t.Errorf("GitHub requests with the merge window off = %q; want only the repository metadata read and its authentication %q", got, want)
		}
	})
}

func windowLoops(t *testing.T, process *dispatchProcess) (evaluator, reconcile bool) {
	t.Helper()
	listening := pprofListening.FindStringSubmatch(process.Output.String())
	if listening == nil {
		t.Fatalf("Dispatch did not log its profiler's address:\n%s", process.Output.String())
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+listening[1]+"/debug/pprof/goroutine?debug=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read goroutine stacks: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK || !strings.HasPrefix(string(body), "goroutine ") {
		t.Fatalf("read goroutine stacks: %d, %v: %.300s", response.StatusCode, err, body)
	}
	stacks := string(body)
	return strings.Contains(stacks, "/mergewindow.Run("), strings.Contains(stacks, "/delivery.(*WindowReconcile).Run(")
}

func startWindowOffRun(t *testing.T, enabled bool) (*dispatchProcess, *windowOffGitHub) {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Window test', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issue for pull request attribution: %v", err)
	}
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	if err := ci.Record(t.Context(), contracts.CIObservation{
		Owner: windowOffOwner, Repo: windowOffName, Number: "7", SHA: windowOffHead, CheckName: "build",
		CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("record a passing build for the pull request head: %v", err)
	}
	publisher := connectEventPublisher(t, natsURL)

	handled := make(chan struct{})
	branch := "trunk"
	if enabled {
		branch = "main"
	}
	github := &windowOffGitHub{t: t, handled: handled, defaultBranch: branch}
	base := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	_, pemText := githubtest.Key(t)
	env := map[string]string{
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.window-off",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_GITHUB_API_BASE":                  base,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": windowOffDeliveryReconcileInterval.String(),
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       "1h",
		"DISPATCH_PPROF_PORT":                       "0",
	}
	if enabled {
		env["DISPATCH_MERGE_WINDOW_REPOS"] = windowOffRepo
		env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = startWindowOffWorker(t)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	testwait.Eventually(t, "the delivery intake to bind", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		return err == nil && info.PushBound
	})
	publishWindowOffPullRequest(t, publisher)
	var state, head string
	if err := database.Pool.QueryRow(t.Context(), `select state, head_sha from pull_request_heads where repo = $1 and number = 7`, windowOffRepo).Scan(&state, &head); err != nil || state != "open" || head != windowOffHead {
		t.Fatalf("intake did not store the open pull request at %s: state=%q head=%q err=%v\n%s", windowOffHead, state, head, err, process.Output.String())
	}
	close(handled)
	if !enabled {
		assertWindowOffStoredDefault(t, database, process)
	}
	return process, github
}

func assertWindowOffStoredDefault(t *testing.T, database *store.Store, process *dispatchProcess) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "GitHub's default branch to be stored without the merge window", func() (withOutput[string], bool) {
		var branch string
		err := database.Pool.QueryRow(ctx, `select base_ref from repository_protected_bases
			where repo=$1 and source='github_default'`, windowOffRepo).Scan(&branch)
		return readWith(fmt.Sprintf("base=%q err=%v", branch, err), process.Output), err == nil && branch == "trunk"
	})
	var windowState bool
	if err := database.Pool.QueryRow(ctx, `select exists (select from merge_window_repositories)
		or exists (select from merge_window_queues) or exists (select from merge_window_verdicts)
		or exists (select from merge_window_events) or exists (select from merge_window_passes)
		or exists (select from merge_window_post_attempts)`).Scan(&windowState); err != nil || windowState {
		t.Fatalf("merge-window state was written with the window off: present=%t err=%v", windowState, err)
	}
}

func publishWindowOffPullRequest(t *testing.T, publisher *bus.Client) {
	t.Helper()
	repo := map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "window-off-pr", EventID: "window-off-event", TraceID: "window-off-trace",
		Body: map[string]any{
			"action": "opened", "number": float64(7), "repository": repo,
			"pull_request": map[string]any{
				"number": float64(7), "state": "open", "title": "ACME-1: Window test", "user": map[string]any{"login": "octocat"},
				"body": "Dispatch: ACME-1",
				"head": map[string]any{"sha": windowOffHead, "ref": "feature", "repo": repo},
				"base": map[string]any{"ref": "main"},
			},
		},
	}, "@legion")
	if len(items) != 1 || items[0].Topic != "notifications.github.acme.window.pr.7" {
		t.Fatalf("want one pull request envelope for acme/window#7, got %+v", items)
	}
	ack, err := publisher.PublishAckWithin(t.Context(), items[0])
	if err != nil {
		t.Fatalf("publish %s: %v", items[0].Topic, err)
	}
	testwait.Until(t, "the delivery intake to acknowledge the pull request", func() (uint64, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return 0, false
		}
		return info.AckFloor.Stream, info.AckFloor.Stream >= ack.Sequence
	})
}

type windowOffGitHub struct {
	t             *testing.T
	handled       <-chan struct{}
	defaultBranch string
	mu            sync.Mutex
	seen          []string
}

func (g *windowOffGitHub) repositoryRequests() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

func (g *windowOffGitHub) serve(w http.ResponseWriter, r *http.Request) {
	const installation = `{"id":1,"permissions":{"checks":"write","contents":"read","metadata":"read","pull_requests":"read"}}`
	label := r.Method + " " + r.URL.Path
	record, status, answer := true, http.StatusOK, ""
	switch label {
	case "GET /app/installations", "GET /app/hook/deliveries":
		record, answer = false, `[]`
	case "GET /app":
		record, answer = false, `{"id":1,"slug":"window-off"}`
	case "GET " + windowOffRepoPath + "/actions/workflows/" + contracts.CIResultsPushPath + "/runs",
		"GET " + windowOffRepoPath + "/actions/workflows/" + contracts.CIResultsPath + "/runs":
		record, answer = false, `{"total_count":0,"workflow_runs":[]}`
	case "GET " + windowOffRepoPath + "/installation", "GET /app/installations/1":
		answer = installation
	case "GET " + windowOffRepoPath:
		if r.URL.RawQuery != "" || r.Header.Get("Authorization") != "Bearer ghs_window_read" {
			g.t.Errorf("%s needs the installation token and no query string", label)
		}
		answer = fmt.Sprintf(`{"id":1,"name":%q,"full_name":%q,"owner":{"login":%q},"default_branch":%q}`,
			windowOffName, windowOffRepo, windowOffOwner, g.defaultBranch)
	case "POST /app/installations/1/access_tokens":
		var grant struct {
			Permissions   map[string]string `json:"permissions"`
			RepositoryIDs []int             `json:"repository_ids"`
		}
		if err := json.NewDecoder(r.Body).Decode(&grant); err != nil {
			g.t.Errorf("decode the token request: %v", err)
		}
		token := "ghs_window_read"
		repositories := []map[string]any{}
		if len(grant.RepositoryIDs) != 0 {
			token = "ghs_window_" + grant.Permissions["checks"] + grant.Permissions["contents"]
			if !slices.Equal(grant.RepositoryIDs, []int{1}) {
				g.t.Errorf("mint requested repositories %v, want only %s (1)", grant.RepositoryIDs, windowOffRepo)
			}
			repositories = append(repositories, map[string]any{"id": 1, "full_name": windowOffRepo})
		}
		body, err := json.Marshal(map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour), "permissions": grant.Permissions, "repositories": repositories})
		if err != nil {
			g.t.Errorf("encode the token answer: %v", err)
		}
		status, answer = http.StatusCreated, string(body)
	case "POST /graphql":
		var query struct {
			Query     string         `json:"query"`
			Variables map[string]any `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			g.t.Errorf("decode the GraphQL request: %v", err)
		}
		kind, data := g.graphQL(query.Query, query.Variables)
		label += " (" + kind + ")"
		answer = `{"data":{` + data + `,"rateLimit":{"cost":1}}}`
	case "GET " + windowOffRepoPath + "/rules/branches/main":
		answer = `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"build"}]}}]`
	case "GET " + windowOffRepoPath + "/commits/" + windowOffHead + "/check-runs":
		name := r.URL.Query().Get("check_name")
		label += " (check_name=" + name + ")"
		if name == checknames.MergeWindowCheck {
			answer = `{"total_count":0,"check_runs":[]}`
		}
	case "POST " + windowOffRepoPath + "/check-runs":
		var run struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			HeadSHA string `json:"head_sha"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != checknames.MergeWindowCheck || run.HeadSHA != windowOffHead || run.Status != "completed" {
			g.t.Errorf("unexpected check-run create: %+v, %v", run, err)
		}
		label += " (" + run.Name + ")"
		status, answer = http.StatusCreated, `{"id":1}`
	}
	if record {
		g.mu.Lock()
		g.seen = append(g.seen, label)
		g.mu.Unlock()
	}
	if answer == "" {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	if label == windowOffQueueRead {
		select {
		case <-g.handled:
		case <-r.Context().Done():
			return
		}
	}
	w.WriteHeader(status)
	_, _ = fmt.Fprint(w, answer)
}

func (g *windowOffGitHub) graphQL(query string, variables map[string]any) (kind, data string) {
	const page = `"pageInfo":{"hasNextPage":false}`
	const approval = `"databaseId":701,"state":"APPROVED","submittedAt":"2026-01-01T00:00:00Z","author":{"login":"alice"},"commit":{"oid":"` + windowOffHead + `"}`
	const pull = `{"number":7,"state":"OPEN","headRefOid":"` + windowOffHead + `","headRefName":"feature","baseRefName":"main","isCrossRepository":false,"isDraft":false,"isInMergeQueue":false,"labels":{"nodes":[]},"latestOpinionatedReviews":{` + page + `,"nodes":[{` + approval + `}]}}`
	const repo = `"repository":{"nameWithOwner":"` + windowOffRepo + `"`
	if variables["owner"] == windowOffOwner && variables["name"] == windowOffName {
		if strings.Contains(query, "pullRequests(states:OPEN") {
			return "open pull request list", repo + `,"pullRequests":{` + page + `,"nodes":[` + pull + `]}}`
		}
		if strings.Contains(query, "mergeQueue") {
			return "merge queue", repo + `,"defaultBranchRef":{"name":"main","target":{"oid":"` + windowOffBase + `"}},"mergeQueue":{"entries":{` + page + `,"nodes":[]}}}`
		}
		if strings.Contains(query, "p0:pullRequest(") && variables["n0"] == float64(7) {
			return "direct pull request read", repo + `,"p0":` + pull + `}`
		}
	}
	g.t.Errorf("unexpected GraphQL request %q with variables %v", query, variables)
	return "unexpected query", `"repository":null`
}

func startWindowOffWorker(t *testing.T) string {
	t.Helper()
	worker := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/conflicts" {
			t.Errorf("unexpected conflict worker request: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var request conflicts.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil || request.Repo != windowOffRepo {
			t.Errorf("invalid conflict worker request for %q: %v", request.Repo, err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		answers := make([]conflicts.Answer, len(request.Questions))
		for i, question := range request.Questions {
			answers[i] = conflicts.Answer{Question: question, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(conflicts.Response{Answers: answers}); err != nil {
			t.Errorf("write conflict worker answer: %v", err)
		}
	}))
	_ = worker.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the conflict worker: %v", err)
	}
	worker.Listener = listener
	worker.Start()
	t.Cleanup(worker.Close)
	return worker.URL
}
