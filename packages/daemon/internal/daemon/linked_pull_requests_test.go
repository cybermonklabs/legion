package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	workflowplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The runtime-level tests of the daemon's work on the pull requests an issue links in Dispatch
// (dispatch://INFRA-5910 D2, D6): a hand-built runtime (linkedRig) over a Postgres of its own, a
// fake GitHub of two repositories, acme/widgets and acme/deploy (linkedGitHub), and a fake
// Dispatch that holds each issue's external links and answers its webhook App check
// (linkDetails). The fake GitHub records every request it was asked, so a test reads which
// repository a read of one pull request was made in. The whole-daemon tests of D3, D4 and D10 are
// in linked_pull_requests_live_test.go.

func TestTaskPullRequestReadUsesTheReviewAppAndTheRequestedNumber(t *testing.T) {
	t.Parallel()
	fixture := linkedPull{repo: "acme/widgets", number: 41, branch: "deps/widgets", base: "main", head: "head-41", state: "open"}
	api := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer review-app-token-for-acme" {
			t.Errorf("task pull request read: %s with authorization %q", r.Method, r.Header.Get("Authorization"))
		}
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls/41":
			_ = json.NewEncoder(w).Encode((&linkedGitHub{}).pullAnswer(fixture))
		case "/repos/acme/widgets/pulls/42":
			http.NotFound(w, r)
		case "/repos/acme/widgets/pulls/43":
			_ = json.NewEncoder(w).Encode((&linkedGitHub{}).pullAnswer(fixture))
		default:
			t.Errorf("unexpected request path: %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}})
	runtime := workflowRuntime{repositories: newRepositories("CAPTURE", ghrepo.Renames{}), tokens: roleTokens{}, githubAPI: api}
	read, err := runtime.readTaskPullRequest(t.Context(), fixture.repo, 41)
	if err != nil || read.Repo != fixture.repo || read.Branch != fixture.branch || read.HeadSHA != fixture.head ||
		read.Number != 41 || read.State != record.PullRequestOpen || read.StreamAt != testStreamPoint {
		t.Fatalf("open pull request read = %+v, %v", read, err)
	}
	missing, err := runtime.readTaskPullRequest(t.Context(), fixture.repo, 42)
	if err != nil || !missing.NotFound || missing.Repo != fixture.repo || missing.Number != 42 ||
		missing.State != "" || missing.StreamAt != (intake.StreamPoint{}) {
		t.Fatalf("missing pull request read = %+v, %v; want GitHub's 404 for #42", missing, err)
	}
	if _, err := runtime.readTaskPullRequest(t.Context(), fixture.repo, 43); err == nil || !strings.Contains(err.Error(), "acme/widgets#43: GitHub answered #41") {
		t.Fatalf("mismatched pull request read = %v; want rejection of GitHub's #41 for #43", err)
	}
}

func TestTaskPullRequestBindingFinishesAfterAnObservedRefusal(t *testing.T) {
	t.Parallel()
	const key, repo, pull, branch = "CAPTURE-1", "acme/widgets", "acme/widgets#41", "deps/widgets"
	for _, tc := range []struct {
		name, base, headRepo, branch, head, reason string
		status                                     int
	}{
		{name: "not_found", status: http.StatusNotFound, reason: "404"},
		{name: "wrong_base_repository", base: "acme/other", headRepo: repo, branch: branch, head: "observed-head", reason: "acme/other"},
		{name: "missing_head", base: repo, headRepo: repo, branch: branch, reason: "head"},
		{name: "missing_branch", base: repo, headRepo: repo, head: "observed-head", reason: "branch"},
		{name: "fork", base: repo, headRepo: "contributor/widgets", branch: branch, head: "observed-head", reason: "contributor/widgets"},
		{name: "transport_error", status: http.StatusBadGateway},
		{name: "same_repository", base: repo, headRepo: repo, branch: branch, head: "observed-head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			github := &linkedGitHub{url: githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/41" {
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					http.NotFound(w, r)
					return
				}
				if tc.status != 0 {
					http.Error(w, "GitHub could not serve the pull request", tc.status)
					return
				}
				fixture := linkedPull{repo: repo, number: 41, branch: tc.branch, base: "main", head: tc.head, state: "open"}
				answer := (&linkedGitHub{}).pullAnswer(fixture)
				answer["base"].(map[string]any)["repo"] = map[string]any{"full_name": tc.base}
				answer["head"].(map[string]any)["repo"] = map[string]any{"full_name": tc.headRepo}
				_ = json.NewEncoder(w).Encode(answer)
			}})}
			steps, err := workflowplan.ParseSteps("reviewer")
			if err != nil {
				t.Fatal(err)
			}
			rig := newLinkedRig(t, pool, github, func(cfg *workflow.Config) { cfg.DefaultSteps = steps })
			ctx := t.Context()
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := seedIssueAt(ctx, tx, rig.w.records, record.Issue{Key: key, Tree: key, Project: "CAPTURE", Repo: repo,
					GitHubRepo: repo, DefaultBranch: "main", Title: key, Status: "in_progress", Rank: "U",
					Phase: phase.Admitted, Generation: 1, OpenedFor: workflowplan.MustParsePullRequest(pull)}, phase.Admitted)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			offer := func() {
				t.Helper()
				issue := linkedIssue(t, pool, key)
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return rig.w.engine.StartFirstPhase(ctx, tx, issue, nil)
				}); err != nil {
					t.Fatal(err)
				}
			}
			offer()
			row := record.OutboxRow{Issue: key, Kind: record.OutboxKindTaskPullRequestRead}
			if err := pool.QueryRow(ctx, "select id from outbox where issue = $1 and kind = $2", key, string(row.Kind)).Scan(&row.ID); err != nil {
				t.Fatalf("read the binding row: %v", err)
			}
			runner := rig.outbox()
			runner.readTaskPullRequest = rig.w.readTaskPullRequest
			if err := runner.runRow(ctx, row); err != nil {
				t.Fatal(err)
			}
			notice := func() []record.Notice { return noticesOfKind(t, pool, key, "pull-request-missing") }
			if tc.status == http.StatusBadGateway {
				var attempts int
				if err := pool.QueryRow(ctx, "select attempts from outbox where id = $1", row.ID).Scan(&attempts); err != nil || attempts != 1 || len(notice()) != 0 {
					t.Fatalf("GitHub's 502: attempts = %d (%v), notices = %+v; want the row kept for retry and no notice", attempts, err, notice())
				}
				return
			}
			assertNoBindingRead := func() {
				t.Helper()
				var reads int
				if err := pool.QueryRow(ctx, "select count(*) from outbox where issue = $1 and kind = $2", key, string(row.Kind)).Scan(&reads); err != nil || reads != 0 {
					t.Errorf("outstanding binding reads = %d (%v), want none", reads, err)
				}
			}
			assertNoBindingRead()
			if tc.reason != "" {
				offer()
				assertNoBindingRead()
			}
			pr := linkedRow(t, pool, repo, 41)
			var starts int
			if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = 'supervise'
				and payload->>'op' = 'start' and payload->>'role' = 'reviewer'`, key).Scan(&starts); err != nil {
				t.Fatal(err)
			}
			if tc.reason == "" {
				if pr == nil || pr.Task != "default" || pr.Branch != branch || starts != 1 || len(notice()) != 0 {
					t.Fatalf("same-repository read: pull request = %+v, reviewer starts = %d, notices = %+v; want one bound task and start", pr, starts, notice())
				}
				return
			}
			var boundBranch string
			if err := pool.QueryRow(ctx, "select branch from plan_tasks where issue = $1 and task = 'default'", key).Scan(&boundBranch); err != nil {
				t.Fatal(err)
			}
			if pr != nil || boundBranch != "" || starts != 0 {
				t.Errorf("unreadable work: pull request = %+v, branch = %q, reviewer starts = %d; want none", pr, boundBranch, starts)
			}
			got := notice()
			if len(got) != 1 || got[0].Role != claim.RoleArchitect || !strings.Contains(got[0].Reason, pull) ||
				!strings.Contains(got[0].Reason, "default") || !strings.Contains(got[0].Reason, tc.reason) {
				t.Errorf("notices = %+v, want one architect notice naming task default, %s and %s", got, pull, tc.reason)
			}
		})
	}
}

// linkedDeploy is the second repository of the tests that link a pull request of another
// repository than the issue's own.
const linkedDeploy = "acme/deploy"

// linkedPull is one pull request of linkedGitHub: its repository, number, head branch, base, head
// commit and state; merged says GitHub merged it; conflicting that it conflicts with its base.
// updatedAt, when set, replaces the default updated_at; mergedAt, when set, is GitHub's merged_at.
type linkedPull struct {
	repo, branch, base, head, state string
	number                          int
	merged, conflicting             bool
	updatedAt, mergedAt             time.Time
}

// linkedGitHub is GitHub's REST and GraphQL APIs over the pull requests it holds, found by
// repository, compared without case, and number. While failPulls is set, it answers each read of
// one pull request with a 502, as GitHub does while it cannot serve the read.
type linkedGitHub struct {
	t         *testing.T
	url       string
	mu        sync.Mutex
	pulls     []linkedPull
	seen      []string
	failPulls bool
}

func newLinkedGitHub(t *testing.T, pulls ...linkedPull) *linkedGitHub {
	t.Helper()
	g := &linkedGitHub{t: t, pulls: pulls}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		g.seen = append(g.seen, r.Method+" "+r.URL.Path)
		g.mu.Unlock()
		g.serve(w, r)
	}})
	return g
}

// find is the pull request number of repo, nil for none.
func (g *linkedGitHub) find(repo string, number int) *linkedPull {
	g.mu.Lock()
	defer g.mu.Unlock()
	for at := range g.pulls {
		if strings.EqualFold(g.pulls[at].repo, repo) && g.pulls[at].number == number {
			return &g.pulls[at]
		}
	}
	return nil
}

// asked is each request GitHub was asked, "<method> <path>", in order.
func (g *linkedGitHub) asked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

// askedAbout is the requests GitHub was asked whose path holds part.
func (g *linkedGitHub) askedAbout(part string) []string {
	var about []string
	for _, ask := range g.asked() {
		if strings.Contains(ask, part) {
			about = append(about, ask)
		}
	}
	return about
}

func (g *linkedGitHub) pullAnswer(p linkedPull) map[string]any {
	mergeable, state := true, "clean"
	if p.conflicting {
		mergeable, state = false, "dirty"
	}
	answer := map[string]any{"number": p.number, "state": p.state, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", p.repo, p.number),
		"body": "", "base": map[string]any{"ref": p.base, "repo": map[string]any{"full_name": p.repo}},
		"head":       map[string]any{"ref": p.branch, "sha": p.head, "repo": map[string]any{"full_name": p.repo}},
		"updated_at": "2026-11-27T00:00:00Z", "mergeable": mergeable, "mergeable_state": state, "merged": p.merged,
		"requested_reviewers": []any{}, "requested_teams": []any{}}
	if !p.updatedAt.IsZero() {
		answer["updated_at"] = p.updatedAt
	}
	if !p.mergedAt.IsZero() {
		answer["merged_at"] = p.mergedAt
	}
	if p.merged {
		answer["merge_commit_sha"] = "merge-" + p.head
		answer["mergeable_state"] = "unknown"
	}
	return answer
}

func (g *linkedGitHub) serve(w http.ResponseWriter, r *http.Request) {
	reply := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	if r.Method == http.MethodPost && r.URL.Path == "/graphql" {
		var request batchRequest
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			g.t.Errorf("decode the GraphQL request: %v", err)
			return
		}
		var numbers []int
		var nodes []map[string]any
		for _, match := range askedAlias.FindAllStringSubmatch(request.Query, -1) {
			var number int
			_, _ = fmt.Sscanf(match[2], "%d", &number)
			numbers = append(numbers, number)
			if pull := g.find(request.Variables.Owner+"/"+request.Variables.Name, number); pull != nil {
				node := batchNode(number, pull.head, "MERGEABLE", "CLEAN")
				node["headRefName"], node["baseRefName"] = pull.branch, pull.base
				nodes = append(nodes, node)
			}
		}
		g.mu.Lock()
		g.seen = append(g.seen, fmt.Sprintf("graphql %s/%s %v", request.Variables.Owner, request.Variables.Name, numbers))
		g.mu.Unlock()
		_, _ = w.Write([]byte(batchAnswer(g.t, numbers, nodes...)))
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/repos/") || len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	repo, rest := parts[0]+"/"+parts[1], strings.Join(parts[2:], "/")
	switch {
	case rest == "":
		reply(map[string]any{"full_name": repo, "default_branch": "main"})
	case rest == "pulls":
		var listed []map[string]any
		head := strings.TrimPrefix(r.URL.Query().Get("head"), parts[0]+":")
		g.mu.Lock()
		for _, pull := range g.pulls {
			if strings.EqualFold(pull.repo, repo) && pull.branch == head && pull.state == "open" {
				listed = append(listed, g.pullAnswer(pull))
			}
		}
		g.mu.Unlock()
		reply(listed)
	case strings.HasPrefix(rest, "pulls/"):
		var number int
		var tail string
		_, _ = fmt.Sscanf(strings.TrimPrefix(rest, "pulls/"), "%d", &number)
		if _, after, found := strings.Cut(strings.TrimPrefix(rest, "pulls/"), "/"); found {
			tail = after
		}
		g.mu.Lock()
		failing := g.failPulls && tail == "" && r.Method == http.MethodGet
		g.mu.Unlock()
		pull := g.find(repo, number)
		switch {
		case failing:
			w.WriteHeader(http.StatusBadGateway)
			reply(map[string]any{"message": "Server Error"})
		case pull == nil:
			http.NotFound(w, r)
		case tail == "":
			g.mu.Lock()
			defer g.mu.Unlock()
			reply(g.pullAnswer(*pull))
		default:
			http.NotFound(w, r)
		}
	case strings.HasPrefix(rest, "collaborators/"):
		reply(map[string]any{"permission": "write", "user": map[string]any{"login": strings.Split(rest, "/")[1]}})
	default:
		http.NotFound(w, r)
	}
}

// linkedWebhookAnswer is one HTTP answer to the webhook App lookup: installed unless explicitly
// missing, or the Dispatch error the lookup failed with.
type linkedWebhookAnswer struct {
	notInstalled bool
	failure      *dispatch.Error
}

func linkedBrokerUnavailable() *dispatch.Error {
	return &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "BROKER_UNAVAILABLE", Message: "the broker is unavailable"}
}

// linkDetails is Dispatch's detail of each issue it holds, with its external links, and its
// webhook App answers by repository. A sequence advances at each lookup and keeps its last answer;
// a repository with no sequence answers installed.
type linkDetails struct {
	url       string
	transport http.RoundTripper
	mu        sync.Mutex
	links     map[string][]string
	webhooks  map[string][]linkedWebhookAnswer
}

func newLinkDetails(t *testing.T) *linkDetails {
	t.Helper()
	d := &linkDetails{links: map[string][]string{}, webhooks: map[string][]linkedWebhookAnswer{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		key, ofIssue := strings.CutPrefix(r.URL.Path, "/api/v2/issues/")
		if !ofIssue {
			key, ofIssue = strings.CutPrefix(r.URL.Path, "/api/v1/issues/")
		}
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/v1/github/app-installation/"):
			repo := strings.TrimPrefix(r.URL.Path, "/api/v1/github/app-installation/")
			var answer linkedWebhookAnswer
			if answers := d.webhooks[repo]; len(answers) > 0 {
				answer = answers[0]
				if len(answers) > 1 {
					d.webhooks[repo] = answers[1:]
				}
			}
			w.Header().Set("Content-Type", "application/json")
			if answer.failure != nil {
				w.WriteHeader(answer.failure.Status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": answer.failure.Code, "error": answer.failure.Message})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]bool{"installed": !answer.notInstalled})
		case ofIssue && key != "" && !strings.Contains(key, "/"):
			links := []map[string]string{}
			for _, url := range d.links[key] {
				links = append(links, map[string]string{"url": url})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"key": key, "project": "CAPTURE", "title": "root", "status": "in_progress", "rank": "U",
				"labels": []string{"legion"}, "last_seq": 7, "resolved_repo": "acme/widgets", "blocked_by": []string{}, "claim": nil, "external_links": links})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	d.url, d.transport = server.URL, server.Client().Transport
	return d
}

func (d *linkDetails) answerWebhook(repo string, answers ...linkedWebhookAnswer) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.webhooks[repo] = answers
}

// linkedRig is the runtime of the tests, over pool, with the engine that applies every fact it
// reads, the repositories GitHub intake is told to hear (heard), and its logs.
type linkedRig struct {
	w        *workflowRuntime
	pool     *store.Pool
	github   *linkedGitHub
	dispatch *linkDetails
	logs     *syncBuffer
	clock    *heldClock
	mu       sync.Mutex
	heard    [][]ghrepo.Repository
}

// newLinkedRig is the tests' runtime over pool and github (linkedRig), its engine built on the
// configuration each of tune changes in turn.
func newLinkedRig(t *testing.T, pool *store.Pool, github *linkedGitHub, tune ...func(*workflow.Config)) *linkedRig {
	t.Helper()
	rig := &linkedRig{pool: pool, github: github, dispatch: newLinkDetails(t), logs: &syncBuffer{}, clock: microClock()}
	log := slog.New(slog.NewJSONHandler(rig.logs, nil))
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	w := &workflowRuntime{
		pool: pool, records: projectRecords{Store: record.NewStore(), project: "CAPTURE"},
		tokens: roleTokens{}, apps: &workflowTokenRecorder{}, installs: &workflowTokenRecorder{},
		dispatch:        dispatch.New(rig.dispatch.url, api.DaemonAPIVersion(), dispatch.BearerTransport("test", rig.dispatch.transport)),
		repositories:    repos,
		dispatchProject: "CAPTURE", bootID: "test-boot", log: log, githubAPI: github.url,
		mergeStates: newMergeStateSet(), mergeStateRunning: map[pullRead]*mergeStateRun{}, baseWake: newWakeSet[string](),
		etags: githubrest.NewETags(etagBytes),
	}
	w.defaultBranches = newDefaultBranches(w.tokens, repos, github.url, time.Hour, rig.clock.Now)
	w.setRepositories = func(_ context.Context, heard []ghrepo.Repository) error {
		rig.mu.Lock()
		defer rig.mu.Unlock()
		rig.heard = append(rig.heard, slices.Clone(heard))
		return nil
	}
	cfg := workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Clock: rig.clock.Now,
		ReadMergeState: w.queueMergeStateOf, ReadBaseMergeStates: w.queueBaseMergeStates,
		LinksTaken: w.linksTaken, HearRepository: w.hearRecorded}
	for _, change := range tune {
		change(&cfg)
	}
	w.engine = workflow.New(record.NewStore(), cfg, log, w.workflowCore)
	w.handlers = []intake.Handler{w.engine}
	rig.w = w
	return rig
}

// captureClaim is role's own claim of issue in the CAPTURE project the rig serves.
func captureClaim(t *testing.T, issue string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("claim token of %s %s: %v", issue, role, err)
	}
	return token
}

// told is the last set of repositories GitHub intake was told to hear.
func (r *linkedRig) told() []ghrepo.Repository {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.heard) == 0 {
		return nil
	}
	return r.heard[len(r.heard)-1]
}

// outbox is the outbox's executors over the rig's runtime, with the reads of GitHub the runtime
// hands it (attach).
func (r *linkedRig) outbox() *outbox {
	return &outbox{log: slog.New(slog.NewJSONHandler(r.logs, nil)), pool: r.pool, records: r.w.records, dispatchProject: "CAPTURE", tokens: roleTokens{},
		githubAPI: r.github.url, repositories: r.w.repositories, handlers: r.w.handlers, now: r.clock.Now,
		readPullRequest: r.w.readPullRequest, applyMergeability: r.w.applyMergeability, mergeStateWait: r.w.mergeStateWait,
		followHead:             r.w.followHead,
		readMergeabilityAnswer: r.w.readMergeabilityAnswer, applyMergeabilityAnswer: r.w.applyMergeabilityAnswer,
		queueMergeStateFollow: r.w.queueMergeStateFollow, readLinkedPullRequest: r.w.readLinkedPullRequest, linkHead: r.w.setLinkHead, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: r.clock.Now}
}

// linkedRow is the record's row of pull request number of repo, nil for none.
func linkedRow(t *testing.T, pool *store.Pool, repo string, number int) *record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pr, err = record.NewStore().PullRequestByNumber(ctx, tx, repo, number)
		return err
	}); err != nil {
		t.Fatalf("read %s#%d: %v", repo, number, err)
	}
	return pr
}

// linkedIssue is the record of key.
func linkedIssue(t *testing.T, pool *store.Pool, key string) record.Issue {
	t.Helper()
	var issue *record.Issue
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil || issue == nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return *issue
}

// seedLinks writes the links of issue to the pull requests named (repository and number), and a
// row of each that holds a branch, as the workflow records a linked pull request (record.Store).
func seedLinks(t *testing.T, pool *store.Pool, issue string, links []record.PullRequestLink, rows ...record.PullRequest) {
	t.Helper()
	records := record.NewStore()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := records.ReplacePullRequestLinks(ctx, tx, issue, links); err != nil {
			return err
		}
		for _, row := range rows {
			if err := records.PutPullRequest(ctx, tx, row); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the links of %s: %v", issue, err)
	}
}

// linkedPullRow is a row of pull request number of repo, open, that issue links.
func linkedPullRow(issue, repo string, number int, branch, head string) record.PullRequest {
	return record.PullRequest{State: record.PullRequestOpen, Issue: issue, Repo: repo, Number: number, Branch: branch, Base: "main", HeadSHA: head, Failing: []string{}}
}

// Each read of an issue's pull requests the daemon makes is made in the repository of the pull
// request it reads, whichever repository the issue's own is (dispatch://INFRA-5910 D6, "the
// daemon's reads in the pull request's own repository"). CAPTURE-1, in merging, has its own pull
// request acme/widgets#86 and links acme/deploy#86, a pull request of the same number in the second
// repository, so a read that names the number in the other repository answers the wrong pull
// request. One row each for the merge state (readPullRequest, the ladder, the batch with its head
// rollup), the permission read (readPermission), the merge-queue read and its
// message, the conflict's second read and its base's rules, the link read, the repository a live
// link makes the daemon hear in the same pass, a link to a repository whose Legion App is not
// installed (refused as unserved, one notice, the close held), and hearing a linked repository in
// GitHub's spelling. Every row reads what GitHub was asked, and fails on a request that names
// acme/widgets for the linked pull request.
func TestTheDaemonReadsEachPullRequestInItsOwnRepository(t *testing.T) {
	t.Parallel()
	seed := func(t *testing.T, github *linkedGitHub) *linkedRig {
		t.Helper()
		pool := isolatedOutboxPool(t)
		seedCapture(t, pool, phase.Merging, "needs_review")
		seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: linkedDeploy, Number: 86}},
			linkedPullRow("CAPTURE-1", linkedDeploy, 86, "fix/deploy", "linked-head"))
		return newLinkedRig(t, pool, github)
	}
	pulls := func() []linkedPull {
		return []linkedPull{{repo: "acme/widgets", number: 86, branch: "legion/CAPTURE-1", base: "main", head: "own-head", state: "open"},
			{repo: linkedDeploy, number: 86, branch: "fix/deploy", base: "main", head: "linked-head", state: "open"}}
	}
	notInWidgets := func(t *testing.T, github *linkedGitHub, what string) {
		t.Helper()
		if asked := github.askedAbout("/repos/acme/widgets/"); len(asked) != 0 {
			t.Errorf("%s asked GitHub %q about acme/widgets, want it to read the linked pull request in acme/deploy alone", what, asked)
		}
		if len(github.askedAbout("deploy")) == 0 {
			t.Errorf("%s asked GitHub nothing about acme/deploy", what)
		}
	}

	t.Run("the merge state: readPullRequest and the ladder", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		linked := linkedRow(t, rig.pool, linkedDeploy, 86)
		if _, pull, err := rig.w.readPullRequest(context.Background(), *linked); err != nil || pull.Head.SHA != "linked-head" {
			t.Fatalf("readPullRequest of the linked pull request = %q, %v; want acme/deploy#86 at linked-head", pull.Head.SHA, err)
		}
		if state, _, _, err := rig.w.readMergeState(context.Background(), pullReadOf(linkedDeploy, 86)); err != nil || state != record.MergeStateClean {
			t.Fatalf("the ladder's read of the linked pull request = %q, %v; want clean", state, err)
		}
		notInWidgets(t, github, "the merge state's reads")
		if own := linkedRow(t, rig.pool, "acme/widgets", 86); !own.StateReadAt.IsZero() {
			t.Errorf("the own pull request acme/widgets#86 was read at %v, want only the linked one read", own.StateReadAt)
		}
		if got := linkedRow(t, rig.pool, linkedDeploy, 86); got.StateReadAt.IsZero() {
			t.Errorf("the linked pull request's record holds no moment of its read: the ladder recorded GitHub's answer on another row")
		}
	})

	t.Run("the batch and its head rollup", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		ctx, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		go rig.w.readMergeStates(ctx)
		rig.w.queueBaseReads(ghrepo.MustParse(linkedDeploy), "main", []baseRequest{{pull: pullReadOf(linkedDeploy, 86)}}, true)
		testwait.Eventually(t, "the batch's query of acme/deploy", func() bool { return len(github.askedAbout("graphql acme/deploy")) > 0 })
		if asked := github.askedAbout("graphql acme/deploy"); !slices.Contains(asked, "graphql acme/deploy [86]") {
			t.Errorf("the batch asked %q, want the query of acme/deploy's pull request 86", asked)
		}
		if asked := github.askedAbout("graphql acme/widgets"); len(asked) != 0 {
			t.Errorf("the batch of acme/deploy asked %q of acme/widgets", asked)
		}
		testwait.Eventually(t, "the linked pull request's merge state recorded", func() bool {
			return !linkedRow(t, rig.pool, linkedDeploy, 86).StateReadAt.IsZero()
		})
	})

	t.Run("the permission read: readPermission", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		if can, err := rig.w.readPermission(context.Background(), ghrepo.MustParse(linkedDeploy), "a-person"); err != nil || !can {
			t.Fatalf("readPermission = %t, %v; want write access", can, err)
		}
		if want := "GET /repos/acme/deploy/collaborators/a-person/permission"; !slices.Contains(github.asked(), want) {
			t.Errorf("GitHub was asked %q, want %q among them", github.asked(), want)
		}
		notInWidgets(t, github, "the permission read")
	})

	t.Run("the merge-queue read and its message", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		row := record.OutboxRow{ID: 1, Issue: "CAPTURE-1"}
		if err := rig.outbox().mergeQueueRead(context.Background(), row, record.MergeQueueRead{Repo: linkedDeploy, Number: 86, Head: "linked-head"}); err != nil {
			t.Fatalf("the merge-queue read of the linked pull request: %v", err)
		}
		notInWidgets(t, github, "the merge-queue read")
		var payload []byte
		if err := rig.pool.QueryRow(context.Background(), `select payload from outbox where issue = 'CAPTURE-1' and kind = $1`, string(record.OutboxKindMergeQueueRemoval)).Scan(&payload); err != nil {
			t.Fatalf("the read queued no merge-queue removal: %v", err)
		}
		var removal record.MergeQueueRemoval
		if err := json.Unmarshal(payload, &removal); err != nil || removal.Repo != linkedDeploy || removal.Number != 86 {
			t.Fatalf("the removal = %+v, %v; want it to name acme/deploy#86", removal, err)
		}
		if message := removal.Message("CAPTURE-1", removal.RepoOf("acme/widgets")); !strings.Contains(message, "acme/deploy#86") {
			t.Errorf("the merger's message %q does not name the linked pull request as acme/deploy#86", message)
		}
	})

	t.Run("the conflict's second read and its base's rules", func(t *testing.T) {
		t.Parallel()
		conflicting := pulls()
		conflicting[1].conflicting = true
		github := newLinkedGitHub(t, conflicting...)
		rig := seed(t, github)
		first := time.Date(2026, 11, 27, 0, 0, 0, 0, time.UTC)
		linked := linkedPullRow("CAPTURE-1", linkedDeploy, 86, "fix/deploy", "linked-head")
		linked.ConflictRead = &record.ConflictRead{Head: "linked-head", Base: "main", At: first}
		if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error { return record.NewStore().PutPullRequest(ctx, tx, linked) }); err != nil {
			t.Fatalf("record the first read: %v", err)
		}
		row := record.OutboxRow{ID: 2, Issue: "CAPTURE-1"}
		if err := rig.outbox().conflictConfirm(context.Background(), row, record.ConflictConfirm{Repo: linkedDeploy, Number: 86, Head: "linked-head", FirstReadAt: first}); err != nil {
			t.Fatalf("the second read of the linked pull request: %v", err)
		}
		if rules := github.askedAbout("/repos/acme/deploy/rules/branches/main"); len(rules) == 0 {
			t.Errorf("GitHub was asked %q, want the rules of acme/deploy's main among them", github.asked())
		}
		notInWidgets(t, github, "the second read")
	})

	t.Run("the link read", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		read, err := rig.w.readLinkedPullRequest(context.Background(), "CAPTURE-1", linkedDeploy, 86)
		if err != nil || read.fact.State != record.PullRequestOpen || read.fact.HeadSHA != "linked-head" || read.fact.HeadRepo != linkedDeploy {
			t.Fatalf("the link read = %+v, %v; want acme/deploy#86 open at linked-head", read.fact, err)
		}
		notInWidgets(t, github, "the link read")
	})

	t.Run("the link read of a missing pull request", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		read, err := rig.w.readLinkedPullRequest(t.Context(), "CAPTURE-1", linkedDeploy, 87)
		if err != nil || !read.fact.NotFound || read.fact.Repo != linkedDeploy || read.fact.Number != 87 ||
			read.fact.State != "" || read.fact.StreamAt != (intake.StreamPoint{}) {
			t.Fatalf("the link read = %+v, %v; want only a 404 observation of acme/deploy#87", read.fact, err)
		}
		const wantID = "link-read:CAPTURE:CAPTURE-1:acme/deploy#87:not-found"
		if read.eventID != wantID {
			t.Fatalf("the link read's event ID = %q; want %q", read.eventID, wantID)
		}
		notInWidgets(t, github, "the link read")
	})

	t.Run("a live link makes the daemon hear its repository in the same pass", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		issue := linkedIssue(t, rig.pool, "CAPTURE-1")
		if _, err := rig.w.heardAtBoot(context.Background()); err != nil {
			t.Fatalf("the boot's heard set: %v", err)
		}
		fact := intake.DispatchIssue{Key: "CAPTURE-1", Seq: 50, Type: "issue.updated", Status: issue.Status, Title: issue.Title, Rank: issue.Rank,
			Links: []intake.PullRequestLink{{Repo: linkedDeploy, Number: 86}, {Repo: "acme/gadgets", Number: 5}}, LinksKnown: true}
		if _, err := intake.ApplyFact(context.Background(), rig.pool, "dispatch", "link-event-"+randomSuffix(t), fact, rig.w.handlers...); err != nil {
			t.Fatalf("apply the event that adds a link: %v", err)
		}
		if !slices.ContainsFunc(rig.told(), func(repo ghrepo.Repository) bool { return strings.EqualFold(repo.String(), "acme/gadgets") }) {
			t.Errorf("GitHub intake was told to hear %v after the link of acme/gadgets#5 committed, want acme/gadgets among them", rig.told())
		}
		var reads int
		if err := rig.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = 'CAPTURE-1' and kind = $1 and payload->>'repo' = 'acme/gadgets'`,
			string(record.OutboxKindPullRequestLinkRead)).Scan(&reads); err != nil || reads != 1 {
			t.Errorf("the outbox holds %d reads of the link to acme/gadgets#5 (%v), want the one the link owes", reads, err)
		}
	})

	t.Run("a link to a repository whose Legion App is not installed", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		rig.w.installs = &workflowTokenRecorder{missing: map[string]bool{"review acme/gadgets": true}}
		seedLinks(t, rig.pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: linkedDeploy, Number: 86}, {Issue: "CAPTURE-1", Repo: "acme/gadgets", Number: 5}})
		o := rig.outbox()
		for pass, id := range []int64{4, 5} {
			if err := o.pullRequestLinkRead(context.Background(), record.OutboxRow{ID: id, Issue: "CAPTURE-1"}, record.PullRequestLinkRead{Repo: "acme/gadgets", Number: 5}); err != nil {
				t.Fatalf("pass %d of the read of the link to acme/gadgets#5: %v", pass+1, err)
			}
		}
		var link *record.PullRequestLink
		if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			link, err = record.NewStore().PullRequestLinkOf(ctx, tx, "acme/gadgets", 5)
			return err
		}); err != nil || link == nil || link.Refused != record.LinkRefusedUnserved {
			t.Fatalf("the link to acme/gadgets#5 = %+v, %v; want it refused as unserved", link, err)
		}
		if told := len(noticeReasons(t, rig.pool, "pr-holds-close")); told != 1 {
			t.Errorf("the architect was sent %d notices that the link holds the close, want one over two passes", told)
		}
		merge := intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: "merge-own", HeadSHA: "code"}
		if _, err := intake.ApplyFact(context.Background(), rig.pool, "github", "merged-own-"+randomSuffix(t), merge, rig.w.handlers...); err != nil {
			t.Fatalf("apply the merge of the own pull request: %v", err)
		}
		if got := linkedIssue(t, rig.pool, "CAPTURE-1"); got.Phase == phase.Done {
			t.Errorf("CAPTURE-1 is %s after its own pull request merged, want the close held while a link names a repository Legion does not serve", got.Phase)
		}
	})

	t.Run("a repository only a link names is heard as GitHub spells it", func(t *testing.T) {
		t.Parallel()
		github := newLinkedGitHub(t, pulls()...)
		rig := seed(t, github)
		seedLinks(t, rig.pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: linkedDeploy, Number: 86}, {Issue: "CAPTURE-1", Repo: "acme-ops/tools", Number: 9}, {Issue: "CAPTURE-1", Repo: "acme-ops/plain", Number: 3}},
			linkedPullRow("CAPTURE-1", "Acme-Ops/Tools", 9, "fix/tools", "tools-head"))
		var heard []ghrepo.Repository
		if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			heard, err = rig.w.heardRepositories(ctx, tx)
			return err
		}); err != nil {
			t.Fatalf("heardRepositories: %v", err)
		}
		names := make([]string, len(heard))
		for at, repo := range heard {
			names[at] = repo.String()
		}
		for _, want := range []string{"Acme-Ops/Tools", "acme-ops/plain", linkedDeploy, "acme/widgets"} {
			if !slices.Contains(names, want) {
				t.Errorf("the repositories heard are %v, want %s among them, spelled so: NATS matches the subject of an event, which carries GitHub's spelling, case-sensitively", names, want)
			}
		}
		if slices.Contains(names, "acme-ops/tools") {
			t.Errorf("the repositories heard are %v, want the lowercase spelling of Acme-Ops/Tools, which no event's subject carries, left out", names)
		}
	})
}

// A pull request a link names under a repository's old name, which GitHub renamed with no
// configured rename, takes its GitHub events under the name GitHub answers it in. CAPTURE-1, in
// merging, links acme/deploy-legacy#7001, and GitHub answers the read of it there with a redirect to
// acme/deploy#7001, open on fix/renamed, its head and its base both in acme/deploy. The runtime's
// intake consumers run over the package's NATS, with the runtime's read of a reviewer's permission
// (reviewerCanWrite), which GitHub answers as write access.
//
//   - A first read of the link, whose fact fails to apply, hears acme/deploy, and GitHub's
//     synchronize of acme/deploy#7001, delivered then, is decoded as an event of the link, as an
//     event of a boot's read or of a read the outbox runs again is before its fact lands.
//   - After the read that records the pull request under the link's name, GitHub intake hears
//     acme/deploy, and GitHub's events of acme/deploy#7001 each reach that row: a person's approval
//     sets the newest deciding review it has seen, a CI settlement of its head records its check
//     run, a push of fix/renamed records the head on its way, and the merge moves it to merged.
//   - CAPTURE-2, recorded on acme/deploy, has its own pull request acme/deploy#7002 on
//     legion/CAPTURE-2 and links it by its old URL, acme/deploy-legacy#7002. After the read of that
//     link, a person's approval of acme/deploy#7002 reaches the task's own row.
//
// The faults it catches: a read that hears only another case spelling of the link's repository,
// under which no event of acme/deploy reaches the daemon; a decoder's index that knows the pull
// request by the link's name alone, under which an event of its branch, which no issue's name
// gives, decodes to nothing; a fact that names acme/deploy, under which the workflow finds no row:
// a review or a settlement is then dropped before any transaction, and a push is taken as a push
// onto a base; a decoder that takes the answered name only once a read's fact has committed,
// under which an event delivered between the hearing and that commit is acknowledged as nobody's
// and never delivered again; and an answered name taken for a task's own pull request, under which
// its reviews leave its own row for the link's. Under each, an event never reaches the row the
// issue's set reads, whose merge holds the issue's close, and whose review decision is what lets
// its merger merge it.
func TestALinkUnderAnOldRepositoryNameTakesItsPullRequestsEventsUnderTheNewName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const legacy = "acme/deploy-legacy"
	pool := isolatedOutboxPool(t)
	seedCapture(t, pool, phase.Merging, "needs_review")
	seedLinks(t, pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: legacy, Number: 7001}})
	github := &linkedGitHub{t: t, pulls: []linkedPull{{repo: linkedDeploy, number: 7001, branch: "fix/renamed", base: "main", head: "renamed-head", state: "open"},
		{repo: linkedDeploy, number: 7002, branch: "legion/CAPTURE-2", base: "main", head: "own-head", state: "open"}}}
	github.url = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		if pull, renamed := strings.CutPrefix(r.URL.Path, "/repos/"+legacy+"/pulls/"); renamed {
			http.Redirect(w, r, "/repos/"+linkedDeploy+"/pulls/"+pull, http.StatusMovedPermanently)
			return
		}
		github.serve(w, r)
	}})
	rig := newLinkedRig(t, pool, github)
	heard, err := rig.w.heardAtBoot(ctx)
	if err != nil {
		t.Fatalf("the boot's heard set: %v", err)
	}
	js := workflowJetStream(t, workflowNATS(t))
	consumers, err := intake.OpenConsumers(ctx, js, pool, intake.ConsumerSpec{Project: "CAPTURE", Repositories: heard,
		AckWait: hangGuardAckWait(t), NakDelay: 10 * time.Millisecond, Logger: quietLogger(), ReviewPermission: rig.w.reviewerCanWrite,
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "the renamed link's consumers"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the renamed link's consumers")})
	if err != nil {
		t.Fatalf("open the intake consumers: %v", err)
	}
	rig.w.consumers, rig.w.setRepositories = consumers, nil
	if err := rig.w.loadLinksAtBoot(ctx); err != nil {
		t.Fatalf("load the decoder's index of the links: %v", err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- consumers.Run(run, rig.w.handlers...) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the intake consumers to stop", done); err != nil {
			t.Error(err)
		}
	})
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the stream of notifications: %v", err)
	}
	publish := func(subject, eventID string, payload map[string]any) {
		t.Helper()
		encoded, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode the payload of %s: %v", eventID, err)
		}
		publishDaemonGrantEnvelope(t, js, subject, "github", eventID, string(encoded))
	}
	none := func() map[string]any { return map[string]any{"count": 0, "checks": []string{}} }

	failing := rig.outbox()
	failing.handlers = []intake.Handler{applyFunc(func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
		return intake.Result{}, errors.New("the database is restarting")
	})}
	if err := failing.pullRequestLinkRead(ctx, record.OutboxRow{ID: 1, Issue: "CAPTURE-1"}, record.PullRequestLinkRead{Repo: legacy, Number: 7001}); err == nil {
		t.Fatalf("the read of the link to %s#7001 whose fact cannot apply answered no error", legacy)
	}
	publish("notifications.github.acme.deploy.pr.7001", "renamed-7001-heard", map[string]any{"kind": "pr", "repo": linkedDeploy, "number": "7001",
		"action": "synchronize", "head_sha": "renamed-head", "base_ref": "main", "head_ref": "fix/renamed", "head_repo": linkedDeploy})
	requireDaemonGrantAcknowledged(t, stream, "legion-go-CAPTURE-github")
	var decoded bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = 'github' and event_id = 'renamed-7001-heard')`).Scan(&decoded); err != nil {
		t.Fatalf("read whether the synchronize of acme/deploy#7001 was applied: %v", err)
	}
	if !decoded {
		t.Errorf("GitHub's synchronize of acme/deploy#7001, delivered once a read had heard acme/deploy and before any read's fact committed, was acknowledged as nobody's, want it decoded as an event of %s#7001", legacy)
	}

	if err := rig.outbox().pullRequestLinkRead(ctx, record.OutboxRow{ID: 2, Issue: "CAPTURE-1"}, record.PullRequestLinkRead{Repo: legacy, Number: 7001}); err != nil {
		t.Fatalf("the read of the link to %s#7001: %v", legacy, err)
	}
	if row := linkedRow(t, pool, legacy, 7001); row == nil || row.State != record.PullRequestOpen || row.Branch != "fix/renamed" {
		t.Fatalf("the record holds %s#7001 as %+v after its read, want it open on fix/renamed", legacy, row)
	}
	var names []string
	if held := rig.w.heard.Load(); held != nil {
		names = repositoryNames(*held)
	}
	if !slices.Contains(names, linkedDeploy) {
		t.Errorf("GitHub intake hears %v after the read GitHub answered in %s, want %s among them: GitHub sends the pull request's events under that name", names, linkedDeploy, linkedDeploy)
	}

	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{Key: "CAPTURE-2", Repo: linkedDeploy, DefaultBranch: "main", GitHubRepo: linkedDeploy,
			Tree: "CAPTURE-2", Project: "CAPTURE", Title: "own", Phase: phase.Merging, Generation: 1, Status: "needs_review", Rank: "V"})

	}); err != nil {
		t.Fatalf("record CAPTURE-2 on %s: %v", linkedDeploy, err)
	}
	seedLinks(t, pool, "CAPTURE-2", []record.PullRequestLink{{Issue: "CAPTURE-2", Repo: legacy, Number: 7002}},
		linkedPullRow("CAPTURE-2", linkedDeploy, 7002, "legion/CAPTURE-2", "own-head"))
	consumers.ReplaceLinks("CAPTURE-2", []intake.PullRequestLink{{Repo: legacy, Number: 7002}})
	if err := rig.outbox().pullRequestLinkRead(ctx, record.OutboxRow{ID: 3, Issue: "CAPTURE-2"}, record.PullRequestLinkRead{Repo: legacy, Number: 7002}); err != nil {
		t.Fatalf("the read of the link to %s#7002: %v", legacy, err)
	}
	publish("notifications.github.acme.deploy.pr.7002.review", "own-7002-review", map[string]any{"kind": "review", "repo": linkedDeploy,
		"number": "7002", "action": "submitted", "state": "approved", "commit_id": "own-head", "head_sha": "own-head", "author": "a-person",
		"body": "approved", "body_truncated": "false", "review_id": "52", "submitted_at": time.Now().UTC().Format(time.RFC3339)})
	publish("notifications.github.acme.deploy.pr.7001.review", "renamed-7001-review", map[string]any{"kind": "review", "repo": linkedDeploy,
		"number": "7001", "action": "submitted", "state": "approved", "commit_id": "renamed-head", "head_sha": "renamed-head", "author": "a-person",
		"body": "approved", "body_truncated": "false", "review_id": "51", "submitted_at": time.Now().UTC().Format(time.RFC3339)})
	publish("notifications.github.acme.deploy.pr.7001.checks", "renamed-7001-checks", map[string]any{"kind": "checks", "repo": linkedDeploy,
		"number": "7001", "sha": "renamed-head", "check_runs": []map[string]any{{"name": "deploy-ci", "id": 7}}, "generation": 1,
		"snapshot": "renamed-settled", "failed": none(), "cancelled": none(), "skipped": none()})
	publish("notifications.github.acme.deploy.push.branch.fix/renamed", "renamed-push", map[string]any{"kind": "push", "repo": linkedDeploy,
		"ref": "refs/heads/fix/renamed", "before": "renamed-head", "after": "pushed-head", "pusher": "a-person"})
	// The merge names no head, so it keeps the pushes the row holds (workflow's merged).
	publish("notifications.github.acme.deploy.pr.7001", "renamed-7001-merged", map[string]any{"kind": "pr", "repo": linkedDeploy, "number": "7001",
		"action": "closed", "merged": "true", "merge_commit_sha": "merge-renamed-head", "base_ref": "main", "head_ref": "fix/renamed",
		"head_repo": linkedDeploy})
	var row *record.PullRequest
	testwait.Eventually(t, "GitHub's merge of acme/deploy#7001 on the row of "+legacy+"#7001", func() bool {
		row = linkedRow(t, pool, legacy, 7001)
		return row != nil && row.State == record.PullRequestMerged
	})
	// GitHub intake handles a consumer's messages in the order they were published, so the rows
	// read at the merge have been through every event published before it.
	if row.ReviewSeen.ID != 51 {
		t.Errorf("the row of %s#7001 has seen the deciding review %+v, want review 51 of acme/deploy#7001", legacy, row.ReviewSeen)
	}
	if !slices.ContainsFunc(row.CheckRuns, func(run record.AttemptRun) bool { return run.Name == "deploy-ci" && run.ID == 7 }) {
		t.Errorf("the row of %s#7001 holds the check runs %+v, want deploy-ci 7 of the settlement of acme/deploy#7001", legacy, row.CheckRuns)
	}
	if !slices.ContainsFunc(row.Pushes, func(push record.ClassifiedPush) bool { return push.SHA == "pushed-head" }) {
		t.Errorf("the row of %s#7001 holds the pushes %+v, want the push of pushed-head onto fix/renamed of acme/deploy", legacy, row.Pushes)
	}
	own := linkedRow(t, pool, linkedDeploy, 7002)
	if own == nil {
		t.Fatalf("the record holds no row of CAPTURE-2's own pull request %s#7002", linkedDeploy)
	}
	if own.ReviewSeen.ID != 52 {
		t.Errorf("CAPTURE-2's own pull request %s#7002 has seen the deciding review %+v, want review 52: a task's own pull request on legion/<KEY> keeps its reviews whatever name a link gives it", linkedDeploy, own.ReviewSeen)
	}
}

// lateIssueRow is Dispatch answering the read of the issue key's row only once the test closes
// answer, after it has sent on asked that the read came: with the fake's own answer, or with fails
// where it is set. The read of every other issue is answered at once.
type lateIssueRow struct {
	dispatch.Client
	key    string
	fails  error
	asked  chan struct{}
	answer chan struct{}
}

func (d *lateIssueRow) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if key != d.key {
		return d.Client.IssueRow(ctx, key)
	}
	select {
	case d.asked <- struct{}{}:
	default:
	}
	select {
	case <-d.answer:
	case <-ctx.Done():
		return dispatch.Issue{}, ctx.Err()
	}
	if d.fails != nil {
		return dispatch.Issue{}, d.fails
	}
	return d.Client.IssueRow(ctx, key)
}

// A child whose own pull request merges while the boot still reads the links of the running issues
// waits in merging for that read, and the boot's fact then judges the merge with what it read. The
// store holds CAPTURE-2, a child of CAPTURE-1, with its own pull request acme/widgets#87 open, as a
// store an earlier release wrote holds it. The boot is recorded (recordBoot) and its fact begun
// (booted), and Dispatch answers the boot's read of CAPTURE-2's links only once GitHub's merge of
// #87, and what each row does after it, has been applied: the merge is recorded and the child
// stands in merging. Once the read lands and the boot's fact is applied:
//   - CAPTURE-2 in merging with no link recorded, where Dispatch links acme/deploy#86, open on
//     GitHub: the child is still in merging with its merge in hand and its phase unfinished
//     (workflow.PhaseFinished), held by that link;
//   - the same, where Dispatch's answer fails: the boot's sweep takes the merge by the links the
//     record holds, none, and the child waits in verifying, not in merging for ever;
//   - CAPTURE-2 in merging with its link of acme/deploy#86 recorded open, which GitHub closes
//     unmerged after the merge, where the read of CAPTURE-2's branches then ends
//     (pullRequestBranchRead) and Dispatch's answer fails: the architect is sent no
//     pr-closed-unmerged, since a merge is in hand and only waits for the boot, and the boot's sweep
//     moves the child into verifying;
//   - CAPTURE-2 in its retro, whose completion moves it into merging after the merge, where Dispatch
//     links acme/deploy#86, open: the move starts the merger, as a move does where a link holds a
//     merge in hand, and after the boot the child is in merging held by that link.
//
// The faults it catches: a merge applied beside the boot's read moves the child out of merging over
// a pull request it links that the record does not hold yet, where a read of its checks can close
// it, and the boot reads no link of a closed issue; a hold on that merge that the boot's fact never
// lifts; a close of the last open pull request of the set told as a close with no merge in hand;
// and a move into merging that starts no merger, under which no worker merges the linked pull
// request the boot then finds holding the close.
func TestAChildMergedWhileTheBootReadsItsLinksWaitsInMergingForTheRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const deployURL = "https://github.com/acme/deploy/pull/86"
	unavailable := &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "Dispatch is unavailable"}
	// heldByTheLink fails unless CAPTURE-2 stands in merging with its merge in hand unfinished
	// (workflow.PhaseFinished) and the record holds acme/deploy#86 open and CAPTURE-2's.
	heldByTheLink := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		child := linkedIssue(t, pool, "CAPTURE-2")
		if child.Phase != phase.Merging {
			t.Fatalf("CAPTURE-2 stands in %s after the boot read its link of acme/deploy#86, open, want merging", child.Phase)
		}
		if linked := linkedRow(t, pool, linkedDeploy, 86); linked == nil || linked.Issue != "CAPTURE-2" || linked.State != record.PullRequestOpen {
			t.Fatalf("the record holds acme/deploy#86 as %+v after the boot, want it open and CAPTURE-2's", linked)
		}
		var finished bool
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			finished, err = workflow.PhaseFinished(ctx, record.NewStore(), ghrepo.Renames{}, tx, child)
			return err
		}); err != nil {
			t.Fatalf("read whether CAPTURE-2's merging is finished: %v", err)
		}
		if finished {
			t.Fatal("CAPTURE-2's merging is finished by its own merge after the boot, want it unfinished: the open acme/deploy#86 it links holds its close")
		}
	}
	// mergerStarts is how many starts of CAPTURE-2's merger the outbox holds.
	mergerStarts := func(t *testing.T, pool *store.Pool) int {
		t.Helper()
		var starts int
		if err := pool.QueryRow(ctx, `select count(*) from outbox where issue = 'CAPTURE-2' and kind = $1 and payload->>'op' = 'start' and payload->>'role' = $2`,
			string(record.OutboxKindSupervise), string(claim.RoleMerger)).Scan(&starts); err != nil {
			t.Fatalf("count the starts of CAPTURE-2's merger: %v", err)
		}
		return starts
	}
	for _, tc := range []struct {
		name string
		// at is the phase CAPTURE-2 stands in at the seed, and linked whether the record then holds
		// its link of acme/deploy#86, open.
		at     phase.Phase
		linked bool
		links  []string
		fails  error
		// during is what happens after GitHub's merge of #87, while the boot's read waits.
		during func(t *testing.T, rig *linkedRig)
		after  func(t *testing.T, pool *store.Pool)
	}{
		{
			name:  "an open pull request Dispatch links holds the close",
			at:    phase.Merging,
			links: []string{deployURL},
			after: heldByTheLink,
		},
		{
			name:  "a read that fails leaves the merge to the boot's sweep",
			at:    phase.Merging,
			fails: unavailable,
			after: func(t *testing.T, pool *store.Pool) {
				if got := linkedIssue(t, pool, "CAPTURE-2").Phase; got != phase.Verifying {
					t.Fatalf("CAPTURE-2 stands in %s after a boot whose read of its links failed, want verifying: the record holds no link, so its merge moves it on", got)
				}
			},
		},
		{
			name:   "the close of the last open pull request of the set tells no close unmerged",
			at:     phase.Merging,
			linked: true,
			fails:  unavailable,
			during: func(t *testing.T, rig *linkedRig) {
				deploy := rig.github.find(linkedDeploy, 86)
				rig.github.mu.Lock()
				deploy.state = "closed"
				rig.github.mu.Unlock()
				closed := intake.PullRequestClosed{Repo: linkedDeploy, Number: 86, HeadSHA: "linked-head"}
				if _, err := intake.ApplyFact(ctx, rig.pool, "github", "deploy-closed", closed, rig.w.handlers...); err != nil {
					t.Fatalf("apply GitHub's close of acme/deploy#86: %v", err)
				}
				var row record.OutboxRow
				if err := rig.pool.QueryRow(ctx, `select id, payload from outbox where issue = 'CAPTURE-2' and kind = $1`,
					string(record.OutboxKindPullRequestBranchRead)).Scan(&row.ID, &row.Payload); err != nil {
					t.Fatalf("the close of acme/deploy#86 queued no read of CAPTURE-2's branches: %v", err)
				}
				row.Kind, row.Issue = record.OutboxKindPullRequestBranchRead, "CAPTURE-2"
				read, err := record.DecodeOutboxPayload(row)
				if err != nil {
					t.Fatalf("decode the read of CAPTURE-2's branches: %v", err)
				}
				o := rig.outbox()
				o.openPullRequestsOn, o.heardSpelling = rig.w.openPullRequestsOn, rig.w.heardSpelling
				if err := o.pullRequestBranchRead(ctx, row, read.(record.PullRequestBranchRead)); err != nil {
					t.Fatalf("read CAPTURE-2's branches after the close of acme/deploy#86: %v", err)
				}
				if told := noticeReasons(t, rig.pool, "pr-closed-unmerged"); len(told) != 0 {
					t.Fatalf("the architect was sent %q at the close of acme/deploy#86, want nothing: CAPTURE-2's merge is in hand and waits for the boot", told)
				}
			},
			after: func(t *testing.T, pool *store.Pool) {
				if got := linkedIssue(t, pool, "CAPTURE-2").Phase; got != phase.Verifying {
					t.Fatalf("CAPTURE-2 stands in %s after the boot, want verifying: the one pull request of its set left open closed, so its merge moves it on", got)
				}
				if told := noticeReasons(t, pool, "pr-closed-unmerged"); len(told) != 0 {
					t.Fatalf("the architect was sent %q, want no close unmerged told: CAPTURE-2's merge moved it on", told)
				}
			},
		},
		{
			name:  "a move into merging over the merge in hand starts the merger",
			at:    phase.Retro,
			links: []string{deployURL},
			during: func(t *testing.T, rig *linkedRig) {
				retro := intake.HandoffComplete{Generation: 1, Issue: "CAPTURE-2", Role: claim.RoleImplementer, Claim: captureClaim(t, "CAPTURE-2", claim.RoleImplementer),
					Summary: "retro done", Commit: "own-head"}
				result, err := complete(t, ctx, rig.pool, "retro-completed", retro, rig.w.handlers...)
				if err != nil || result.Refusal != nil {
					t.Fatalf("apply the implementer's completion of CAPTURE-2's retro = %+v, %v; want it applied", result.Refusal, err)
				}
				if started := mergerStarts(t, rig.pool); started != 1 {
					t.Fatalf("the move of CAPTURE-2 into merging queued %d starts of its merger, want one: until the boot has read its links, a link may hold its merge in hand, which the merger works", started)
				}
			},
			after: heldByTheLink,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			root := "CAPTURE-1"
			records := record.NewStore()
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Project: "CAPTURE", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U"}, phase.Implementing); err != nil {
					return err
				}
				if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: "CAPTURE-2", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root,
					Parent: &root, Project: "CAPTURE", Title: "child", Phase: tc.at, Generation: 1, Status: "in_progress", Rank: "V"}, tc.at); err != nil {
					return err
				}
				if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: "CAPTURE-2", Role: claim.RoleImplementer, Claim: captureClaim(t, "CAPTURE-2", claim.RoleImplementer)}); err != nil {
					return err
				}
				return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: "CAPTURE-2", Repo: "acme/widgets", Number: 87,
					Branch: "legion/CAPTURE-2", Base: "main", HeadSHA: "own-head", Failing: []string{}, Generation: 1})
			}); err != nil {
				t.Fatalf("seed CAPTURE-2 in %s under CAPTURE-1: %v", tc.at, err)
			}
			if tc.linked {
				seedLinks(t, pool, "CAPTURE-2", []record.PullRequestLink{{Issue: "CAPTURE-2", Repo: linkedDeploy, Number: 86}},
					linkedPullRow("CAPTURE-2", linkedDeploy, 86, "fix/deploy", "linked-head"))
			}
			github := newLinkedGitHub(t, linkedPull{repo: "acme/widgets", number: 87, branch: "legion/CAPTURE-2", base: "main", head: "own-head", state: "open"},
				linkedPull{repo: linkedDeploy, number: 86, branch: "fix/deploy", base: "main", head: "linked-head", state: "open"})
			rig := newLinkedRig(t, pool, github)
			rig.dispatch.mu.Lock()
			rig.dispatch.links["CAPTURE-2"] = tc.links
			rig.dispatch.mu.Unlock()
			late := &lateIssueRow{Client: rig.w.dispatch, key: "CAPTURE-2", fails: tc.fails, asked: make(chan struct{}, 1), answer: make(chan struct{})}
			rig.w.dispatch = late
			var answered sync.Once
			answer := func() { answered.Do(func() { close(late.answer) }) }

			if err := rig.w.recordBoot(ctx, st, stateTestRun, api.Settings{}); err != nil {
				t.Fatalf("record the boot: %v", err)
			}
			boot := rig.w.takeBoot()
			var bootErr error
			booted := make(chan struct{})
			go func() {
				defer close(booted)
				bootErr = rig.w.booted(ctx, boot)
			}()
			t.Cleanup(func() {
				answer()
				testwait.Receive(t, "the boot's fact to end", booted)
			})
			testwait.Receive(t, "the boot's read of CAPTURE-2's links", late.asked)

			own := github.find("acme/widgets", 87)
			github.mu.Lock()
			own.state, own.merged = "closed", true
			github.mu.Unlock()
			merge := intake.PullRequestMerged{Repo: "acme/widgets", Number: 87, MergeSHA: "merge-own", HeadSHA: "own-head", Base: "main"}
			if _, err := intake.ApplyFact(ctx, pool, "github", "own-merged", merge, rig.w.handlers...); err != nil {
				t.Fatalf("apply GitHub's merge of acme/widgets#87: %v", err)
			}
			if tc.during != nil {
				tc.during(t, rig)
			}
			if own := linkedRow(t, pool, "acme/widgets", 87); own == nil || own.State != record.PullRequestMerged {
				t.Fatalf("the record holds acme/widgets#87 as %+v after GitHub's merge, want it merged", own)
			}
			if got := linkedIssue(t, pool, "CAPTURE-2").Phase; got != phase.Merging {
				t.Fatalf("CAPTURE-2 stands in %s once its own pull request merged while the boot still read its links, want merging until the boot has read them", got)
			}

			answer()
			testwait.Receive(t, "the boot's fact", booted)
			if bootErr != nil {
				t.Fatalf("apply the boot: %v", bootErr)
			}
			tc.after(t, pool)
		})
	}
}

// A read of a verifying issue's checks that lands while the boot still reads the links of the
// running issues neither closes the issue nor opens its production checks, the boot's fact then
// holds the close by the link it read, and the end of that hold lets the close be judged as it is
// with no hold. The store holds CAPTURE-1 in verifying, at the merge of its own pull request
// acme/widgets#86 that this engine applied before the boot was recorded, and no link, as a store an
// earlier release wrote holds it, while Dispatch links acme/deploy#86, open on GitHub. The boot is
// recorded (recordBoot) and its fact begun (booted), and Dispatch answers the boot's read of
// CAPTURE-1's links only once a read of CAPTURE-1's checks in which every check passes, made after
// the merge, has been applied (intake.CloseChecksRead, as the outbox applies its read). In a project
// that runs a production check, whose close also waits for that check, and in one that runs none,
// where the read leaves the close waiting for nothing the store holds:
//   - after the read, CAPTURE-1 still stands in verifying and no production check of it is open;
//   - after the boot's fact, CAPTURE-1 still stands in verifying, its stored wait names
//     acme/deploy#86 as an open pull request that holds its close, and no production check of it
//     is open;
//   - once Dispatch no longer links acme/deploy#86, which ends that hold, the close is judged as it
//     is with no hold: in the project that runs none, CAPTURE-1 closes at that event; in the one
//     that runs a production check, CAPTURE-1 stays in verifying, and the read of its checks that
//     follows (as the outbox runs the read the end of the hold asks for) opens the production check
//     of its merge, merge-code.
//
// The faults it catches: a close judged beside the boot's read that closes the issue over a pull
// request it links that the record does not hold yet, after which the boot takes no link of the
// issue, since it left the workflow, and nothing reopens it; a production check opened beside that
// read, while a pull request of the issue's set holds its close; and a hold that outlives the boot's
// fact, under which the issue neither closes nor opens its checks once nothing holds its close.
func TestAVerifyingIssuesCloseReadWhileTheBootReadsItsLinksWaitsForTheRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// openChecks is each production check of CAPTURE-1 that stands open.
	openChecks := func(t *testing.T, pool *store.Pool) []record.ProductionCheck {
		t.Helper()
		var checks []record.ProductionCheck
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			checks, err = record.NewStore().ProductionChecksOfIssue(ctx, tx, "CAPTURE-1")
			return err
		}); err != nil {
			t.Fatalf("read CAPTURE-1's production checks: %v", err)
		}
		return slices.DeleteFunc(checks, func(check record.ProductionCheck) bool { return !check.Open() })
	}
	for _, tc := range []struct {
		name string
		// check is the role the project's production check is worked by, "" for none.
		check claim.Role
	}{
		{name: "a project that runs a production check", check: claim.RoleTester},
		{name: "a project that runs none"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
			if err != nil {
				t.Fatalf("open the store: %v", err)
			}
			t.Cleanup(st.Close)
			seedCapture(t, pool, phase.Merging, "needs_review")
			github := newLinkedGitHub(t, linkedPull{repo: "acme/widgets", number: 86, branch: "legion/CAPTURE-1", base: "main", head: "code", state: "closed", merged: true},
				linkedPull{repo: linkedDeploy, number: 86, branch: "fix/deploy", base: "main", head: "linked-head", state: "open"})
			rig := newLinkedRig(t, pool, github, func(cfg *workflow.Config) {
				cfg.ProductionCheckRole, cfg.ProductionCheckBound = tc.check, time.Hour
			})
			merge := intake.PullRequestMerged{Repo: "acme/widgets", Number: 86, MergeSHA: "merge-code", HeadSHA: "code", Base: "main"}
			if _, err := intake.ApplyFact(ctx, pool, "github", "own-merged", merge, rig.w.handlers...); err != nil {
				t.Fatalf("apply GitHub's merge of acme/widgets#86: %v", err)
			}
			if got := linkedIssue(t, pool, "CAPTURE-1").Phase; got != phase.Verifying {
				t.Fatalf("CAPTURE-1 stands in %s after the merge of its own pull request, want verifying", got)
			}
			rig.dispatch.mu.Lock()
			rig.dispatch.links["CAPTURE-1"] = []string{"https://github.com/acme/deploy/pull/86"}
			rig.dispatch.mu.Unlock()
			late := &lateIssueRow{Client: rig.w.dispatch, key: "CAPTURE-1", asked: make(chan struct{}, 1), answer: make(chan struct{})}
			rig.w.dispatch = late
			var answered sync.Once
			answer := func() { answered.Do(func() { close(late.answer) }) }

			if err := rig.w.recordBoot(ctx, st, stateTestRun, api.Settings{}); err != nil {
				t.Fatalf("record the boot: %v", err)
			}
			boot := rig.w.takeBoot()
			var bootErr error
			booted := make(chan struct{})
			go func() {
				defer close(booted)
				bootErr = rig.w.booted(ctx, boot)
			}()
			t.Cleanup(func() {
				answer()
				testwait.Receive(t, "the boot's fact to end", booted)
			})
			testwait.Receive(t, "the boot's read of CAPTURE-1's links", late.asked)

			read := intake.CloseChecksRead{Issue: "CAPTURE-1", Generation: 1, ReadAt: time.Now().Add(time.Second),
				Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: "CAPTURE-1"}}}
			if result, err := intake.ApplyFact(ctx, pool, "outbox", "close-read", read, rig.w.handlers...); err != nil || result.Refusal != nil {
				t.Fatalf("apply the read of CAPTURE-1's checks = %+v, %v; want it applied", result.Refusal, err)
			}
			if got := linkedIssue(t, pool, "CAPTURE-1").Phase; got != phase.Verifying {
				t.Fatalf("CAPTURE-1 stands in %s after a read in which each of its checks passes, applied while the boot still read its links, want verifying until the boot has read them", got)
			}
			if open := openChecks(t, pool); len(open) != 0 {
				t.Fatalf("CAPTURE-1 has the production checks %+v open after a read of its checks applied while the boot still read its links, want none until the boot has read them", open)
			}

			answer()
			testwait.Receive(t, "the boot's fact", booted)
			if bootErr != nil {
				t.Fatalf("apply the boot: %v", bootErr)
			}
			issue := linkedIssue(t, pool, "CAPTURE-1")
			if issue.Phase != phase.Verifying {
				t.Fatalf("CAPTURE-1 stands in %s after the boot read its link of acme/deploy#86, open, want verifying", issue.Phase)
			}
			var stored record.StoredWait
			if err := json.Unmarshal(issue.CloseWait, &stored); err != nil {
				t.Fatalf("decode CAPTURE-1's stored wait %s: %v", issue.CloseWait, err)
			}
			if !slices.ContainsFunc(stored.PullRequests, func(held record.WaitPullRequest) bool {
				return strings.EqualFold(held.Repo, linkedDeploy) && held.Number == 86 && held.Hold == record.PullRequestHoldOpen
			}) {
				t.Fatalf("CAPTURE-1's stored wait names the pull requests %+v after the boot, want acme/deploy#86 open among them: the link the boot read holds its close", stored.PullRequests)
			}
			if open := openChecks(t, pool); len(open) != 0 {
				t.Fatalf("CAPTURE-1 has the production checks %+v open after the boot, want none: the open acme/deploy#86 it links holds its close", open)
			}

			removed := intake.DispatchIssue{Key: "CAPTURE-1", Seq: 50, Type: "issue.updated", Status: issue.Status, Title: issue.Title, Rank: issue.Rank,
				Links: []intake.PullRequestLink{}, LinksKnown: true}
			if _, err := intake.ApplyFact(ctx, pool, "dispatch", "link-removed", removed, rig.w.handlers...); err != nil {
				t.Fatalf("apply Dispatch's event that removes the link of acme/deploy#86: %v", err)
			}
			if tc.check == "" {
				if got := linkedIssue(t, pool, "CAPTURE-1").Phase; got != phase.Done {
					t.Fatalf("CAPTURE-1 stands in %s once its link of acme/deploy#86 went after the boot, want done: each of its checks passed, and nothing holds its close any more", got)
				}
				return
			}
			again := read
			again.ReadAt = read.ReadAt.Add(time.Second)
			if result, err := intake.ApplyFact(ctx, pool, "outbox", "close-read-again", again, rig.w.handlers...); err != nil || result.Refusal != nil {
				t.Fatalf("apply the read of CAPTURE-1's checks after its link went = %+v, %v; want it applied", result.Refusal, err)
			}
			if got := linkedIssue(t, pool, "CAPTURE-1").Phase; got != phase.Verifying {
				t.Fatalf("CAPTURE-1 stands in %s after the read that followed the end of its hold, want verifying: its close waits for its production check", got)
			}
			if open := openChecks(t, pool); len(open) != 1 || open[0].MergeSHA != "merge-code" {
				t.Fatalf("CAPTURE-1 has the production checks %+v open after the read that followed the end of its hold, want the one of its merge, merge-code", open)
			}
		})
	}
}

// seedWebhookIssue records an implementing run with the same links in the store and Dispatch,
// and no pull request rows. seedCapture is not this baseline: it records the task's own #86.
func (r *linkedRig) seedWebhookIssue(t *testing.T, numbers ...int) {
	t.Helper()
	seedTickIssue(t, r.pool, record.Issue{Key: "CAPTURE-1", Tree: "CAPTURE-1", Project: "CAPTURE",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "root",
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 7})
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := r.w.records.OpenTreeLifecycle(ctx, tx, project, "CAPTURE-1", treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return r.w.records.MarkRunStarted(ctx, tx, "CAPTURE-1", 1, "CAPTURE-1", r.clock.Now(), true)
	}); err != nil {
		t.Fatalf("record the implementing run and its lifecycle: %v", err)
	}
	var links []record.PullRequestLink
	var urls []string
	for _, number := range numbers {
		links = append(links, record.PullRequestLink{Issue: "CAPTURE-1", Repo: linkedDeploy, Number: number})
		urls = append(urls, fmt.Sprintf("https://github.com/%s/pull/%d", linkedDeploy, number))
	}
	seedLinks(t, r.pool, "CAPTURE-1", links)
	r.dispatch.mu.Lock()
	r.dispatch.links["CAPTURE-1"] = urls
	r.dispatch.mu.Unlock()
	var rows int
	if err := r.pool.QueryRow(t.Context(), "select count(*) from pull_requests").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("baseline pull request rows = %d, %v; want none, including the task's own", rows, err)
	}
}

func (r *linkedRig) webhookLinks(t *testing.T) []record.PullRequestLink {
	t.Helper()
	var links []record.PullRequestLink
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		links, err = r.w.records.PullRequestLinksOf(ctx, tx, "CAPTURE-1")
		return err
	}); err != nil {
		t.Fatalf("read the stored links: %v", err)
	}
	return links
}

func (r *linkedRig) refuseWebhookLinks(t *testing.T) {
	t.Helper()
	at := r.clock.Now()
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		links, err := r.w.records.PullRequestLinksOf(ctx, tx, "CAPTURE-1")
		if err != nil {
			return err
		}
		for _, link := range links {
			if err := r.w.records.SetPullRequestLinkRefused(ctx, tx, link.Repo, link.Number, record.LinkRefusedUnserved); err != nil {
				return err
			}
			if err := r.w.records.SetPullRequestLinkTold(ctx, tx, link.Repo, link.Number, &at); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("persist the earlier refusals and their told marks: %v", err)
	}
}

func (r *linkedRig) webhookReads(t *testing.T) []record.OutboxRow {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select id, payload, attempts, next_at, last_error, lease_token, lease_until
		from outbox where issue = 'CAPTURE-1' and kind = $1 order by id`, string(record.OutboxKindPullRequestLinkRead))
	if err != nil {
		t.Fatalf("read the durable link reads: %v", err)
	}
	defer rows.Close()
	var reads []record.OutboxRow
	for rows.Next() {
		row := record.OutboxRow{Issue: "CAPTURE-1", Kind: record.OutboxKindPullRequestLinkRead}
		if err := rows.Scan(&row.ID, &row.Payload, &row.Attempts, &row.NextAt, &row.LastError, &row.LeaseToken, &row.LeaseUntil); err != nil {
			t.Fatalf("read the durable link read: %v", err)
		}
		reads = append(reads, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the durable link reads: %v", err)
	}
	return reads
}

func (r *linkedRig) applyWebhookBoot(t *testing.T) *intake.BootLinks {
	t.Helper()
	links := r.w.readLinksAtBoot(t.Context())
	if links == nil {
		t.Fatal("the boot read no issue's links")
	}
	if _, err := intake.ApplyFact(t.Context(), r.pool, "daemon", "linked-webhook-boot",
		intake.DaemonBooted{Boot: 1, Links: links}, r.w.handlers...); err != nil {
		t.Fatalf("apply the actual boot read: %v", err)
	}
	return links
}

func TestLinkedWebhookBootRetriesSavedRefusalsUntilLookupRecovers(t *testing.T) {
	t.Parallel()
	github := newLinkedGitHub(t)
	rig := newLinkedRig(t, isolatedOutboxPool(t), github)
	rig.seedWebhookIssue(t, 86, 87)
	start := rig.clock.Now()
	rig.refuseWebhookLinks(t)
	saved := rig.webhookLinks(t)
	if len(saved) != 2 {
		t.Fatalf("saved links = %+v, want both unchanged links", saved)
	}
	for _, link := range saved {
		if link.Refused != record.LinkRefusedUnserved || link.ToldAt == nil || !link.ToldAt.Equal(start) {
			t.Fatalf("baseline link = %+v, want the persisted unserved refusal and told mark", link)
		}
	}
	rig.clock.advance(2 * time.Minute)
	github.mu.Lock()
	github.pulls = []linkedPull{
		{repo: linkedDeploy, number: 86, branch: "fix/open", base: "main", head: "open-head", state: "open", updatedAt: rig.clock.Now()},
		{repo: linkedDeploy, number: 87, branch: "fix/merged", base: "main", head: "merged-head", state: "closed", merged: true,
			mergedAt: start.Add(time.Minute), updatedAt: start.Add(time.Minute)},
	}
	github.mu.Unlock()
	rig.dispatch.answerWebhook(linkedDeploy, linkedWebhookAnswer{failure: linkedBrokerUnavailable()})

	boot := rig.applyWebhookBoot(t)
	if len(boot.Issues["CAPTURE-1"].Links) != 2 || len(boot.Reads) != 0 {
		t.Errorf("boot = %+v, want both unchanged links and no completed reads while the lookup fails", boot)
	}
	queued := rig.webhookReads(t)
	if len(queued) != 2 {
		t.Fatalf("durable link reads = %+v, want one for each saved refusal despite its told mark", queued)
	}
	for _, row := range queued {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("decode the queued link read: %v", err)
		}
		read, ok := payload.(record.PullRequestLinkRead)
		if !ok || read.Repo != linkedDeploy || read.Number != 86 && read.Number != 87 || read.Cleared || row.Attempts != 0 {
			t.Fatalf("queued read = %+v, row = %+v; want an initial read of an unchanged link", payload, row)
		}
	}

	runner := rig.outbox()
	attempted := rig.clock.Now()
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the failed outbox attempts: %v", err)
	}
	retried := rig.webhookReads(t)
	if len(retried) != len(queued) {
		t.Fatalf("durable reads after failure = %+v, want both rows still queued, not completed refusals", retried)
	}
	next := attempted
	for at, row := range retried {
		if row.ID != queued[at].ID || row.Attempts != 1 || !row.NextAt.After(attempted) ||
			!strings.Contains(row.LastError, "BROKER_UNAVAILABLE") || row.LeaseToken != "" || row.LeaseUntil != nil {
			t.Errorf("retry state = %+v, want the same unleased row, one attempt, a future next_at and the lookup error", row)
		}
		if row.NextAt.After(next) {
			next = row.NextAt
		}
	}
	for _, link := range rig.webhookLinks(t) {
		if link.Refused != record.LinkRefusedUnserved || link.ToldAt == nil || !link.ToldAt.Equal(start) {
			t.Errorf("link after failed retry = %+v, want its saved refusal and told mark unchanged", link)
		}
		if pr := linkedRow(t, rig.pool, link.Repo, link.Number); pr != nil {
			t.Errorf("pull request after failed retry = %+v, want no row before the lookup answers", pr)
		}
	}
	if told := noticeReasons(t, rig.pool, "pr-holds-close"); len(told) != 0 {
		t.Errorf("failed lookups sent %q, want no new completed-refusal notice", told)
	}
	if held := rig.w.repositories.entryOf(linkedDeploy); held.webhookApp == "" || held.readError != "" {
		t.Errorf("repository diagnostics = %+v, want the webhook failure separate from admission", held)
	}

	rig.dispatch.answerWebhook(linkedDeploy, linkedWebhookAnswer{})
	rig.clock.advance(next.Sub(rig.clock.Now()))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("retry after the webhook lookup recovers: %v", err)
	}
	if reads := rig.webhookReads(t); len(reads) != 0 {
		t.Errorf("durable link reads after recovery = %+v, want both finished", reads)
	}
	links := rig.webhookLinks(t)
	if len(links) != len(saved) {
		t.Fatalf("links after recovery = %+v, want both unchanged links", links)
	}
	for at, link := range links {
		if link.Issue != saved[at].Issue || link.Repo != saved[at].Repo || link.Number != saved[at].Number ||
			link.Refused != "" || link.ToldAt != nil || link.ClearedRead {
			t.Errorf("recovered link = %+v, want the same link with refusal and told mark cleared", link)
		}
	}
	if pr := linkedRow(t, rig.pool, linkedDeploy, 86); pr == nil || pr.Issue != "CAPTURE-1" || pr.State != record.PullRequestOpen {
		t.Errorf("recovered open pull request = %+v, want CAPTURE-1's open #86", pr)
	}
	if pr := linkedRow(t, rig.pool, linkedDeploy, 87); pr == nil || pr.Issue != "CAPTURE-1" || pr.State != record.PullRequestMerged ||
		pr.MergeSHA != "merge-merged-head" || !pr.MergedAt.Equal(start.Add(time.Minute)) {
		t.Errorf("recovered current-run merge = %+v, want CAPTURE-1's #87 merged during this run", pr)
	}
	if held := rig.w.repositories.entryOf(linkedDeploy); held.webhookApp != "" || held.readError != "" {
		t.Errorf("repository diagnostics after recovery = %+v, want no remaining gap", held)
	}
	if issue := linkedIssue(t, rig.pool, "CAPTURE-1"); issue.Phase != phase.Implementing || issue.Generation != 1 || issue.Status != "in_progress" {
		t.Errorf("issue after recovery = %+v, want the same implementing run", issue)
	}
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, err := rig.w.records.RunRetro(ctx, tx, "CAPTURE-1", 1)
		if err != nil {
			return err
		}
		if run == nil || !run.StartedAt.Equal(start) {
			t.Errorf("run after recovery = %+v, want its original start at %s", run, start)
		}
		lifecycle, found, err := rig.w.records.TreeLifecycle(ctx, tx, project, "CAPTURE-1")
		if err == nil && (!found || lifecycle.Epoch != 1 || !lifecycle.OpenUnderWorkflow()) {
			t.Errorf("lifecycle after recovery = %+v, found %t; want its original open epoch", lifecycle, found)
		}
		return err
	}); err != nil {
		t.Fatalf("read the unchanged run and lifecycle: %v", err)
	}
}

func TestLinkedWebhookFailedLookupLeavesFreshLinkUnread(t *testing.T) {
	t.Parallel()
	for _, failure := range []*dispatch.Error{
		linkedBrokerUnavailable(),
		{Status: http.StatusBadGateway, Code: "GITHUB_UNREADABLE", Message: "GitHub did not answer"},
	} {
		t.Run(failure.Code, func(t *testing.T) {
			t.Parallel()
			github := newLinkedGitHub(t, linkedPull{repo: linkedDeploy, number: 86, branch: "fix/deploy", base: "main", head: "linked-head", state: "open"})
			rig := newLinkedRig(t, isolatedOutboxPool(t), github)
			rig.seedWebhookIssue(t, 86)
			rig.dispatch.answerWebhook(linkedDeploy, linkedWebhookAnswer{failure: failure})
			read := record.PullRequestLinkRead{Repo: linkedDeploy, Number: 86}
			err := rig.outbox().pullRequestLinkRead(t.Context(), mustOutboxRow(t, "CAPTURE-1", read, rig.clock.Now()), read)
			var refused *dispatch.Error
			if !errors.As(err, &refused) || refused.Code != failure.Code || refused.Status != failure.Status {
				t.Errorf("fresh failed lookup = %v, want the semantic Dispatch failure %s", err, failure.Code)
			}
			links := rig.webhookLinks(t)
			if len(links) != 1 || links[0].Refused != "" || links[0].ToldAt != nil || links[0].ClearedRead {
				t.Errorf("fresh link after lookup failure = %+v, want it unread, not refused or told", links)
			}
			if pr := linkedRow(t, rig.pool, linkedDeploy, 86); pr != nil {
				t.Errorf("fresh failed lookup recorded %+v, want no pull request row", pr)
			}
			if told := noticeReasons(t, rig.pool, "pr-holds-close"); len(told) != 0 {
				t.Errorf("fresh failed lookup sent %q, want no completed-refusal notice", told)
			}
		})
	}
}

func TestLinkedWebhookBootDoesNotMemoizeFailedLookupForSameRepository(t *testing.T) {
	t.Parallel()
	github := newLinkedGitHub(t,
		linkedPull{repo: linkedDeploy, number: 86, branch: "fix/first", base: "main", head: "first-head", state: "open"},
		linkedPull{repo: linkedDeploy, number: 87, branch: "fix/second", base: "main", head: "second-head", state: "open"})
	rig := newLinkedRig(t, isolatedOutboxPool(t), github)
	rig.seedWebhookIssue(t, 86, 87)
	rig.dispatch.answerWebhook(linkedDeploy,
		linkedWebhookAnswer{failure: linkedBrokerUnavailable()},
		linkedWebhookAnswer{})
	boot := rig.applyWebhookBoot(t)
	if len(boot.Reads) != 1 || boot.Reads[0].Number != 87 || boot.Reads[0].State != record.PullRequestOpen {
		t.Errorf("boot reads = %+v, want the second link read successfully after the first lookup failed", boot.Reads)
	}
	if pr := linkedRow(t, rig.pool, linkedDeploy, 87); pr == nil || pr.Issue != "CAPTURE-1" || pr.State != record.PullRequestOpen {
		t.Errorf("second link's row = %+v, want it recorded in the same boot pass", pr)
	}
	if pr := linkedRow(t, rig.pool, linkedDeploy, 86); pr != nil {
		t.Errorf("first link's row = %+v, want it still owed to its queued retry", pr)
	}
	reads := rig.webhookReads(t)
	if len(reads) != 1 || reads[0].Attempts != 0 {
		t.Fatalf("reads after the mixed boot pass = %+v, want only the first link's initial retry queued", reads)
	}
	payload, err := record.DecodeOutboxPayload(reads[0])
	read, ok := payload.(record.PullRequestLinkRead)
	if err != nil || !ok || read.Number != 86 {
		t.Fatalf("queued read = %+v, %v; want the first link's", payload, err)
	}
	if err := rig.outbox().RunOnce(t.Context()); err != nil {
		t.Fatalf("retry the first link: %v", err)
	}
	if reads := rig.webhookReads(t); len(reads) != 0 {
		t.Errorf("reads after recovery = %+v, want the first link's read finished", reads)
	}
	for _, link := range rig.webhookLinks(t) {
		pr := linkedRow(t, rig.pool, link.Repo, link.Number)
		if link.Refused != "" || link.ToldAt != nil || pr == nil || pr.Issue != "CAPTURE-1" || pr.State != record.PullRequestOpen {
			t.Errorf("recovered same-repository link = %+v, row = %+v; want both open with no refusal", link, pr)
		}
	}
}

func TestLinkedWebhookDeterministicRefusalsFinishTheirReads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer linkedWebhookAnswer
	}{
		{name: "missing route", answer: linkedWebhookAnswer{failure: &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "route not found"}}},
		{name: "App not installed", answer: linkedWebhookAnswer{notInstalled: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newLinkedGitHub(t)
			rig := newLinkedRig(t, isolatedOutboxPool(t), github)
			rig.seedWebhookIssue(t, 86)
			rig.dispatch.answerWebhook(linkedDeploy, tc.answer)
			installed, err := rig.w.dispatch.WebhookAppInstalled(t.Context(), linkedDeploy)
			if tc.answer.failure != nil {
				if !dispatch.Missing(err) {
					t.Fatalf("missing-route fixture = %v, want dispatch.Missing", err)
				}
			} else if err != nil || installed {
				t.Fatalf("not-installed fixture = %t, %v; want confirmed installed:false", installed, err)
			}
			enqueueOutbox(t, rig.pool, rig.w.records,
				mustOutboxRow(t, "CAPTURE-1", record.PullRequestLinkRead{Repo: linkedDeploy, Number: 86}, rig.clock.Now()))
			if err := rig.outbox().RunOnce(t.Context()); err != nil {
				t.Fatalf("run the deterministic refusal: %v", err)
			}
			if reads := rig.webhookReads(t); len(reads) != 0 {
				t.Errorf("deterministic refusal left %+v queued, want the read finished without retry", reads)
			}
			links := rig.webhookLinks(t)
			if len(links) != 1 || links[0].Refused != record.LinkRefusedUnserved || links[0].ToldAt == nil || links[0].ClearedRead {
				t.Errorf("deterministically refused link = %+v, want unserved and told", links)
			}
			if told := noticeReasons(t, rig.pool, "pr-holds-close"); len(told) != 1 {
				t.Errorf("deterministic refusal sent %q, want one close-hold notice", told)
			}
			if pr := linkedRow(t, rig.pool, linkedDeploy, 86); pr != nil {
				t.Errorf("deterministic refusal recorded %+v, want no pull request row", pr)
			}
		})
	}
}

func TestLinkedWebhookRecoveryKeepsEarlierRunMergeExcluded(t *testing.T) {
	t.Parallel()
	github := newLinkedGitHub(t)
	rig := newLinkedRig(t, isolatedOutboxPool(t), github)
	rig.seedWebhookIssue(t, 86)
	start := rig.clock.Now()
	rig.refuseWebhookLinks(t)
	rig.clock.advance(time.Minute)
	github.mu.Lock()
	github.pulls = []linkedPull{{repo: linkedDeploy, number: 86, branch: "fix/earlier", base: "main", head: "earlier-head", state: "closed", merged: true,
		mergedAt: start.Add(-time.Minute), updatedAt: rig.clock.Now()}}
	github.mu.Unlock()
	rig.dispatch.answerWebhook(linkedDeploy, linkedWebhookAnswer{failure: linkedBrokerUnavailable()})
	rig.applyWebhookBoot(t)
	if reads := rig.webhookReads(t); len(reads) != 1 {
		t.Fatalf("earlier-run link after failed boot lookup = %+v, want its durable retry", reads)
	}
	rig.dispatch.answerWebhook(linkedDeploy, linkedWebhookAnswer{})
	if err := rig.outbox().RunOnce(t.Context()); err != nil {
		t.Fatalf("read the earlier-run merge after lookup recovery: %v", err)
	}
	links := rig.webhookLinks(t)
	if len(links) != 1 || links[0].Refused != "" || links[0].ToldAt != nil || !links[0].ClearedRead {
		t.Errorf("earlier-run link after recovery = %+v, want no refusal and ClearedRead set", links)
	}
	if pr := linkedRow(t, rig.pool, linkedDeploy, 86); pr != nil {
		t.Errorf("recovered earlier-run merge recorded %+v, want no row for a genuine pre-run merge", pr)
	}
	if reads := rig.webhookReads(t); len(reads) != 0 {
		t.Errorf("earlier-run reads after recovery = %+v, want the exclusion completed, not retried", reads)
	}
}

// linkedGadgets is the repository of acme/gadgets#5, the pull request CAPTURE-1 links in the tests
// of a link read that keeps failing (seedGadgetLink).
const linkedGadgets = "acme/gadgets"

// gadgetPull is the request of GitHub that each run of the read of CAPTURE-1's link to
// acme/gadgets#5 makes.
const gadgetPull = "GET /repos/acme/gadgets/pulls/5"

// seedGadgetLink records CAPTURE-1 at phase at and status status, its run begun and its tree's
// lifecycle open as seedWebhookIssue records them, with a link to acme/gadgets#5, which the record
// holds no row of, and one read of that link due now. It answers the read's row.
func (r *linkedRig) seedGadgetLink(t *testing.T, at phase.Phase, status string) record.OutboxRow {
	t.Helper()
	seedTickIssue(t, r.pool, record.Issue{Key: "CAPTURE-1", Tree: "CAPTURE-1", Project: "CAPTURE",
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "root",
		Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: "U", LastDispatchSeq: 7})
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		if _, err := r.w.records.OpenTreeLifecycle(ctx, tx, project, "CAPTURE-1", treelifecycle.AuthorityWorkflow); err != nil {
			return err
		}
		return r.w.records.MarkRunStarted(ctx, tx, "CAPTURE-1", 1, "CAPTURE-1", r.clock.Now(), true)
	}); err != nil {
		t.Fatalf("record the run of CAPTURE-1 and its lifecycle: %v", err)
	}
	seedLinks(t, r.pool, "CAPTURE-1", []record.PullRequestLink{{Issue: "CAPTURE-1", Repo: linkedGadgets, Number: 5}})
	enqueueOutbox(t, r.pool, r.w.records,
		mustOutboxRow(t, "CAPTURE-1", record.PullRequestLinkRead{Repo: linkedGadgets, Number: 5}, r.clock.Now()))
	reads := r.webhookReads(t)
	if len(reads) != 1 {
		t.Fatalf("the seeded reads of CAPTURE-1's links = %+v, want the one read of acme/gadgets#5", reads)
	}
	return reads[0]
}

// A read of a linked pull request that keeps failing waits twice as long after each failure, from
// one second up to an hour (workflow.ReadAgainMost), and never stops; an event that asks for the
// read again queues a fresh read, due at once, beside the one that waits. CAPTURE-1, implementing,
// links acme/gadgets#5, which the record holds no row of, and GitHub answers each read of that pull
// request with a 502. The read runs 14 times, each when its row comes due: GitHub is asked once at
// each run, and after each failure the row is due 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024 and
// 2048 s later, then an hour later twice. Then GitHub answers, and its merge of #5
// (readUnrecordedLink) queues a second read, due now with no failed attempt, which the next drain
// runs while the first still waits: the record holds #5 merged.
//
// The faults it catches: a link read that keeps the outbox's backoff, which stops climbing at 64 s
// and so reads GitHub about once a minute for as long as GitHub cannot serve the read; and an
// event's read folded into the read that waits, which then waits out that read's hour.
func TestAFailingLinkReadBacksOffToAnHourAndAnEventReadsAtOnce(t *testing.T) {
	t.Parallel()
	github := newLinkedGitHub(t)
	github.mu.Lock()
	github.failPulls = true
	github.mu.Unlock()
	rig := newLinkedRig(t, isolatedOutboxPool(t), github)
	failing := rig.seedGadgetLink(t, phase.Implementing, "in_progress")
	runner := rig.outbox()
	delays := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 32 * time.Second,
		64 * time.Second, 128 * time.Second, 256 * time.Second, 512 * time.Second, 1024 * time.Second, 2048 * time.Second, time.Hour, time.Hour}
	for i, want := range delays {
		attempt := i + 1
		reads := rig.webhookReads(t)
		if len(reads) != 1 || reads[0].ID != failing.ID {
			t.Fatalf("before attempt %d the reads of CAPTURE-1's links = %+v, want read %d alone", attempt, reads, failing.ID)
		}
		rig.clock.advance(reads[0].NextAt.Sub(rig.clock.Now()))
		ran := rig.clock.Now()
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatalf("attempt %d of the failing read: %v", attempt, err)
		}
		if asked := github.askedAbout(gadgetPull); len(asked) != attempt {
			t.Fatalf("after attempt %d GitHub was asked %q, want one read of acme/gadgets#5 at each attempt", attempt, asked)
		}
		reads = rig.webhookReads(t)
		if len(reads) != 1 || reads[0].ID != failing.ID || reads[0].Attempts != attempt {
			t.Fatalf("after attempt %d the reads = %+v, want read %d alone, with %d failed attempts", attempt, reads, failing.ID, attempt)
		}
		if got := reads[0].NextAt.Sub(ran); got != want {
			t.Fatalf("after failed attempt %d the read is due %s later, want %s: a failed link read waits twice as long after each failure, from a second up to an hour",
				attempt, got, want)
		}
	}

	mergedAt := rig.clock.Now()
	github.mu.Lock()
	github.failPulls = false
	github.pulls = []linkedPull{{repo: linkedGadgets, number: 5, branch: "fix/gadget", base: "main", head: "gadget-head", state: "closed", merged: true,
		mergedAt: mergedAt, updatedAt: mergedAt}}
	github.mu.Unlock()
	merge := intake.PullRequestMerged{Repo: linkedGadgets, Number: 5, MergeSHA: "merge-gadget-head", HeadSHA: "gadget-head", Base: "main", MergedAt: mergedAt}
	if _, err := intake.ApplyFact(t.Context(), rig.pool, "github", "merged-gadget-"+randomSuffix(t), merge, rig.w.handlers...); err != nil {
		t.Fatalf("apply GitHub's merge of acme/gadgets#5: %v", err)
	}
	reads := rig.webhookReads(t)
	if len(reads) != 2 || reads[0].ID != failing.ID || reads[0].Attempts != len(delays) {
		t.Fatalf("after the merge the reads of CAPTURE-1's links = %+v, want read %d still waiting its hour and a fresh read beside it", reads, failing.ID)
	}
	if fresh := reads[1]; fresh.Attempts != 0 || !fresh.NextAt.Equal(mergedAt) {
		t.Fatalf("the read the merge queued = %+v, want it due now (%s) with no failed attempt", fresh, mergedAt)
	}

	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the read the merge queued: %v", err)
	}
	if asked := github.askedAbout(gadgetPull); len(asked) != len(delays)+1 {
		t.Errorf("GitHub was asked %q, want one read of acme/gadgets#5 more, the merge's, while the backed-off read waits", asked)
	}
	if after := rig.webhookReads(t); len(after) != 1 || after[0].ID != failing.ID {
		t.Errorf("after the merge's read the reads of CAPTURE-1's links = %+v, want only read %d, still waiting its hour", after, failing.ID)
	}
	if pr := linkedRow(t, rig.pool, linkedGadgets, 5); pr == nil || pr.Issue != "CAPTURE-1" || pr.State != record.PullRequestMerged {
		t.Errorf("acme/gadgets#5 = %+v, want CAPTURE-1's pull request recorded merged by the merge's read", pr)
	}
}

// A read of a linked pull request whose issue is out of the workflow ends at its 24th failed
// attempt, with one ERROR line that names its issue, its kind, the bound and its last error, since
// nothing waits on it: a re-admission and a next change read the issue's links again. In the
// workflow the read keeps retrying, since a link whose pull request the record holds no row of
// holds the issue's close. CAPTURE-1 links acme/gadgets#5, which GitHub answers with a 502 at every
// read, and the read runs 24 times, each when its row comes due:
//
//   - a: CAPTURE-1 at done in backlog. The row stands after each of the first 23 failed attempts and
//     is gone after the 24th, GitHub was asked 24 times, and one end line names CAPTURE-1, the link
//     read's kind, the bound `24 failed attempts` and GitHub's 502;
//   - b: CAPTURE-1 implementing. The row stands with 24 failed attempts, and no end line is logged.
//
// The faults it catches: a read of an issue out of the workflow that never ends, which reads GitHub
// every hour for an issue nobody works; and an end that ignores the issue's state, which leaves a
// running issue's close held by a link nothing reads again.
func TestALeftoverLinkReadEndsAfterItsTwentyFourthFailedAttempt(t *testing.T) {
	t.Parallel()
	const ends = "outbox row ends: its issue is out of the workflow and its read kept failing past its bound"
	const bound = 24
	for _, tc := range []struct {
		name   string
		at     phase.Phase
		status string
		left   bool
	}{
		{name: "a at done in backlog", at: phase.Done, status: "backlog", left: true},
		{name: "b implementing", at: phase.Implementing, status: "in_progress"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := newLinkedGitHub(t)
			github.mu.Lock()
			github.failPulls = true
			github.mu.Unlock()
			rig := newLinkedRig(t, isolatedOutboxPool(t), github)
			failing := rig.seedGadgetLink(t, tc.at, tc.status)
			runner := rig.outbox()
			for attempt := 1; attempt <= bound; attempt++ {
				reads := rig.webhookReads(t)
				if len(reads) != 1 || reads[0].ID != failing.ID || reads[0].Attempts != attempt-1 {
					t.Fatalf("before attempt %d the reads of CAPTURE-1's links = %+v, want read %d standing with %d failed attempts", attempt, reads, failing.ID, attempt-1)
				}
				rig.clock.advance(reads[0].NextAt.Sub(rig.clock.Now()))
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Fatalf("attempt %d of the failing read: %v", attempt, err)
				}
			}
			if asked := github.askedAbout(gadgetPull); len(asked) != bound {
				t.Errorf("GitHub was asked %q, want one read of acme/gadgets#5 at each of the %d attempts", asked, bound)
			}
			reads := rig.webhookReads(t)
			lines := loggedMessages(t, rig.logs.String(), ends)
			if !tc.left {
				if len(reads) != 1 || reads[0].ID != failing.ID || reads[0].Attempts != bound {
					t.Errorf("the reads of CAPTURE-1's links = %+v, want read %d standing with %d failed attempts: its issue is in the workflow", reads, failing.ID, bound)
				}
				if len(lines) != 0 {
					t.Errorf("the outbox logged %v, want no end of a read whose issue is in the workflow", lines)
				}
				return
			}
			if len(reads) != 0 {
				t.Errorf("after its %dth failed attempt the reads of CAPTURE-1's links = %+v, want read %d ended: its issue is out of the workflow", bound, reads, failing.ID)
			}
			if len(lines) != 1 {
				t.Fatalf("the outbox logged %d lines %q, want one: %v", len(lines), ends, lines)
			}
			line := lines[0]
			if line["level"] != "ERROR" || line["row"] != float64(failing.ID) || line["issue"] != "CAPTURE-1" ||
				line["kind"] != string(record.OutboxKindPullRequestLinkRead) || line["bound"] != "24 failed attempts" {
				t.Errorf("the end line = %v, want an ERROR naming row %d, CAPTURE-1, %s and the bound 24 failed attempts",
					line, failing.ID, record.OutboxKindPullRequestLinkRead)
			}
			if text, _ := line["error"].(string); !strings.Contains(text, "502") {
				t.Errorf("the end line's error = %q, want GitHub's 502 that failed the read", text)
			}
		})
	}
}
