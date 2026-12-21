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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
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
	// The skip stays here, before the subtests, although storetest.Open skips too: a skip of the
	// subtests alone would still print this test's PASS line with no database, and that line is
	// what the issue's check c-off reads.
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		if os.Getenv("GITHUB_ACTIONS") == "true" { // CI's target starts the server: a skip there tests nothing
			t.Fatal(storetest.DatabaseURLEnv + " must be set to run this process test")
		}
		t.Skip(storetest.DatabaseURLEnv + " must be set to run this process test")
	}
	t.Parallel()
	t.Run("repository_named", func(t *testing.T) {
		t.Parallel()
		process, github, _ := startWindowOffRunWithApps(t, true, "", "")
		rules := "GET " + windowOffRepoPath + "/rules/branches/main"
		post := "POST " + windowOffRepoPath + "/check-runs (" + mergewindow.CheckRunName + ")"
		if !testwait.Holds(15*time.Second, testwait.Poll, func() bool {
			got := github.requests(true)
			return slices.Contains(got, windowOffQueueRead) && slices.Contains(got, rules) && slices.Contains(got, post)
		}) {
			t.Fatalf("want the merge queue read, branch rules read and %s. GitHub saw %q\n%s", post, github.requests(false), process.Output.String())
		}
		if evaluator, reconcile, stacks := windowLoops(t, process); !evaluator || !reconcile {
			t.Fatalf("with %s named, the merge window's evaluator runs %t and its reconcile %t; want both running:\n%s", windowOffRepo, evaluator, reconcile, stacks)
		}
	})
	t.Run("no_repository_named", func(t *testing.T) {
		t.Parallel()
		process, github, _ := startWindowOffRunWithApps(t, false, "", "")
		// Startup starts the merge window's evaluator and its reconcile before the process serves,
		// and only when a repository is named, so their goroutines are the state to read.
		if evaluator, reconcile, stacks := windowLoops(t, process); evaluator || reconcile {
			t.Fatalf("with no repository named, the merge window's evaluator runs %t and its reconcile %t; want neither:\n%s", evaluator, reconcile, stacks)
		}
		if got := github.requests(true); len(got) != 0 {
			t.Errorf("GitHub saw window requests with no repository named: %q", got)
		}
		if lines := process.Output.Lines(`msg="dispatch: merge window on"`); len(lines) != 0 {
			t.Errorf("Dispatch logged a merge window start with no repository named:\n%s", lines)
		}
	})
}

func TestTheWindowReconcilerGetsTheVerificationApps(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, app string
		want      []string
	}{
		{name: "configured", app: "5341305"},
		{name: "unset", want: []string{contracts.DispatchVerificationCheck}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			process, _, database := startWindowOffRunWithApps(t, true, "5341305", tc.app)
			summary := testwait.Until(t, "the window to store the CI bucket's check runs", func() (cistore.Summary, bool) {
				var raw []byte
				err := database.Pool.QueryRow(t.Context(), `select settlement from pull_request_window_checks
					where repo = $1 and number = 7 and head_sha = $2 and not unread`,
					windowOffRepo, windowOffHead).Scan(&raw)
				var summary cistore.Summary
				if err != nil || json.Unmarshal(raw, &summary) != nil {
					return summary, false
				}
				return summary, slices.ContainsFunc(summary.CheckRuns, func(run cistore.CheckRunRef) bool {
					return run.Name == contracts.DispatchVerificationCheck && run.ID == 2 && run.Conclusion == "failure"
				})
			})
			if !slices.Equal(summary.Failed.Checks, tc.want) {
				t.Fatalf("window failed group = %v, want %v\n%s", summary.Failed.Checks, tc.want, process.Output.String())
			}
		})
	}
}

// windowLoops reads the goroutine stacks from the process's profiler and reports whether the merge
// window's evaluator (mergewindow.Run) and its reconcile (delivery.WindowReconcile.Run) each hold
// a goroutine, with the stacks it read.
func windowLoops(t *testing.T, process *dispatchProcess) (evaluator, reconcile bool, stacks string) {
	t.Helper()
	listening := pprofListening.FindStringSubmatch(process.Output.String())
	if listening == nil {
		t.Fatalf("Dispatch logged no line naming the profiler's address:\n%s", process.Output.String())
	}
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, "http://"+listening[1]+"/debug/pprof/goroutine?debug=2", nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("read the goroutine stacks from the profiler: %v", err)
	}
	body, err := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil || response.StatusCode != http.StatusOK {
		t.Fatalf("read the goroutine stacks from the profiler: %d, %v: %.300s", response.StatusCode, err, body)
	}
	stacks = string(body)
	return strings.Contains(stacks, "/mergewindow.Run("), strings.Contains(stacks, "/delivery.(*WindowReconcile).Run("), stacks
}

func startWindowOffRunWithApps(t *testing.T, enabled bool, listenerApp, dispatchApp string) (*dispatchProcess, *windowOffGitHub, *store.Store) {
	t.Helper()
	database := storetest.Open(t)
	// The pull request's body trailer names this real issue and outranks commit trailers, so the
	// intake attributes the head with no GitHub read; a title mention alone would read commits first.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ('ACME', 'Acme', 'alice', 'acme/window');
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('ACME-1', 'ACME', 1, 'Window test', '{"kind":"user","id":"alice"}', 'U');
	`); err != nil {
		t.Fatalf("seed the issue for pull request attribution: %v", err)
	}
	_, natsURL := testnats.Start(t)
	var options []cistore.Option
	if listenerApp != "" {
		options = append(options, cistore.WithVerificationApps([]string{listenerApp}))
	}
	ci := makeCIStateBucket(t, natsURL, options...)
	if err := ci.Record(t.Context(), contracts.CIObservation{
		Owner: windowOffOwner, Repo: windowOffName, Number: "7", SHA: windowOffHead, CheckName: "build",
		CheckRunID: 1, Status: "completed", Conclusion: "success", ObservedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("record a passing build for the pull request head: %v", err)
	}
	if listenerApp != "" {
		if err := ci.Record(t.Context(), contracts.CIObservation{
			Owner: windowOffOwner, Repo: windowOffName, Number: "7", SHA: windowOffHead,
			CheckName: contracts.DispatchVerificationCheck, CheckRunID: 2, AppID: listenerApp,
			Status: "completed", Conclusion: "failure", ObservedAt: time.Now().Format(time.RFC3339),
		}); err != nil {
			t.Fatalf("record the marked verification run: %v", err)
		}
	}
	publisher := connectEventPublisher(t, natsURL)

	handled := make(chan struct{})
	github := &windowOffGitHub{t: t, handled: handled}
	base := githubtest.Server(t, githubtest.Spec{Handle: github.serve})
	_, pemText := githubtest.Key(t)
	env := map[string]string{
		"DISPATCH_APP_CLIENT_ID":                    "Iv1.window-off",
		"DISPATCH_APP_PEM_B64":                      pemText,
		"DISPATCH_GITHUB_API_BASE":                  base,
		"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": windowOffDeliveryReconcileInterval.String(),
		// The CI bucket lets the window read CI state, but the separate CI reconcile's
		// first tick is well outside the test, so it cannot account for any of these calls.
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL": "1h",
		// The profiler serves the goroutine stacks windowLoops reads.
		"DISPATCH_PPROF_PORT": "0",
	}
	env[contracts.VerificationAppEnvVar] = dispatchApp
	if enabled {
		env["DISPATCH_MERGE_WINDOW_REPOS"] = windowOffRepo
		env["DISPATCH_MERGE_WINDOW_WORKER_URL"] = startWindowOffWorker(t)
	}
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	process.waitHealthy(t)
	consumer := func() (bound bool, acknowledged uint64) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.DispatchDeliveryDurable)
		if err != nil {
			return false, 0
		}
		return info.PushBound, info.AckFloor.Stream
	}
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		bound, _ := consumer()
		return bound
	}) {
		t.Fatalf("Dispatch never bound its delivery intake:\n%s", process.Output.String())
	}
	sequence := publishWindowOffPullRequest(t, publisher)
	if !testwait.Holds(10*time.Second, testwait.Poll, func() bool {
		_, acknowledged := consumer()
		return acknowledged >= sequence
	}) {
		t.Fatalf("Dispatch's delivery intake did not acknowledge the pull request at stream sequence %d:\n%s", sequence, process.Output.String())
	}
	var state, head string
	if err := database.Pool.QueryRow(t.Context(), `select state, head_sha from pull_request_heads where repo = $1 and number = 7`, windowOffRepo).Scan(&state, &head); err != nil || state != "open" || head != windowOffHead {
		t.Fatalf("intake did not store the open pull request at %s: state=%q head=%q err=%v\n%s", windowOffHead, state, head, err, process.Output.String())
	}
	close(handled)
	return process, github, database
}

func publishWindowOffPullRequest(t *testing.T, publisher *bus.Client) uint64 {
	t.Helper()
	// Use the listener's normalizer and publish its single PR envelope to the real stream.
	repo := map[string]any{"full_name": windowOffRepo, "name": windowOffName, "owner": map[string]any{"login": windowOffOwner}}
	items := contracts.GithubEnvelopes(contracts.GithubEnvelopeInput{
		Event: "pull_request", Delivery: "window-off-pr", EventID: "window-off-event", TraceID: "window-off-trace",
		Body: map[string]any{
			"action": "opened", "number": float64(7), "repository": repo,
			"pull_request": map[string]any{
				"number": float64(7),
				"state":  "open", "title": "ACME-1: Window test", "user": map[string]any{"login": "octocat"},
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
	return ack.Sequence
}

type windowOffRequest struct {
	label  string
	window bool
}

type windowOffGitHub struct {
	t       *testing.T
	handled <-chan struct{}
	mu      sync.Mutex
	seen    []windowOffRequest
}

func (g *windowOffGitHub) requests(windowOnly bool) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, req := range g.seen {
		if !windowOnly || req.window {
			out = append(out, req.label)
		}
	}
	return out
}

func (g *windowOffGitHub) serve(w http.ResponseWriter, r *http.Request) {
	const installation = `{"id":1,"permissions":{"checks":"write","contents":"read","metadata":"read","pull_requests":"read"}}`
	label := r.Method + " " + r.URL.Path
	window, status, answer := true, http.StatusOK, ""
	switch label {
	case "GET /app/installations", "GET /app/hook/deliveries":
		// The rate reader gets an empty installation list, so it reads no counters or
		// installation tokens. The redelivery sweep also gets an empty delivery list.
		window, answer = false, `[]`
	case "GET /app":
		// The rate reader reads the same App identity as the window's publisher.
		window, answer = false, `{"id":1,"slug":"window-off"}`
	case "GET " + windowOffRepoPath + "/installation", "GET /app/installations/1":
		answer = installation
	case "GET " + windowOffRepoPath:
		answer = `{"id":1,"full_name":"` + windowOffRepo + `"}`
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
		if name == mergewindow.CheckRunName {
			answer = `{"total_count":0,"check_runs":[]}`
		}
	case "POST " + windowOffRepoPath + "/check-runs":
		var run struct {
			Name    string `json:"name"`
			Status  string `json:"status"`
			HeadSHA string `json:"head_sha"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != mergewindow.CheckRunName || run.HeadSHA != windowOffHead || run.Status != "completed" {
			g.t.Errorf("unexpected check-run create: %+v, %v", run, err)
		}
		label += " (" + run.Name + ")"
		status, answer = http.StatusCreated, `{"id":1}`
	}
	g.mu.Lock()
	g.seen = append(g.seen, windowOffRequest{label, window})
	g.mu.Unlock()
	if answer == "" {
		githubtest.Unexpected(g.t, w, r)
		return
	}
	if label == windowOffQueueRead {
		// Do not let startup reconcile repair the PR head before the intake writes it.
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
	// alice's approval of windowOffHead is her latest opinion.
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
