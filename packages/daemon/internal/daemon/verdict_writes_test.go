package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/verdict"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// verdictAppLogin is the implement App's bot login in these rigs, verdictAppSlug the slug GitHub
// names that App by on each check run it made, and verdictAppNumber the App's id there, which the
// writer's configuration names as verdictAppID (github_apps.implement.app_id). verdictBotNumber is
// the id of the App's bot user, which each status it creates names as its creator's.
const (
	verdictAppLogin        = "legion-app[bot]"
	verdictAppSlug         = "legion-app"
	verdictAppNumber int64 = 1001
	verdictAppID           = "1001"
	verdictBotNumber int64 = 2001
)

// verdictLeases is roleTokens with the verdict token (verdictTokens), as appauth.Manager mints it
// for a key: a token of its own, and the identity of the implement App's bot, whose noreply email
// names the bot user's id (appauth.BotUserID). minted counts the verdict tokens asked for.
type verdictLeases struct {
	roleTokens
	minted *atomic.Int64
}

func (t verdictLeases) VerdictToken(_ context.Context, owner string) (appauth.Lease, error) {
	if t.minted != nil {
		t.minted.Add(1)
	}
	return appauth.Lease{Token: verdictToken(owner), ExpiresAt: time.Now().Add(time.Hour),
		Identity: appauth.GitIdentity{Name: verdictAppLogin, Email: fmt.Sprintf("%d+%s@users.noreply.github.com", verdictBotNumber, verdictAppLogin)}}, nil
}

// verdictToken is the verdict token verdictLeases mints on owner.
func verdictToken(owner string) string { return "verdict-token-for-" + owner }

// readToken is the implement App's read token roleTokens mints on owner.
func readToken(owner string) string {
	return string(appauth.Implement) + "-app-token-for-" + owner + "-read"
}

// tokenModeTokens mints as roleTokens does, and answers the verdict token as a daemon in token
// mode does (appauth.ErrNoVerdictToken).
type tokenModeTokens struct{ roleTokens }

func (tokenModeTokens) VerdictToken(context.Context, string) (appauth.Lease, error) {
	return appauth.Lease{}, appauth.ErrNoVerdictToken
}

// ciReviewer is the bot login acme/widgets' verdict entry names as its ci_reviewer.
const ciReviewer = "example-ci-review[bot]"

// widgetsEntry is acme/widgets as a verdict repository whose entry names its ci_reviewer.
var widgetsEntry = config.VerdictRepository{Repository: ghrepo.MustParse("acme/widgets"), CIReviewer: ciReviewer}

// widgets is acme/widgets, the rigs' verdict repository.
var widgets = ghrepo.MustParse("acme/widgets")

// fakeRun is one check run GitHub holds at a head: its id, name, conclusion, the slug of the App
// that made it, and the title and summary of its output.
type fakeRun struct {
	ID         int64
	Head       string
	Name       string
	Conclusion string
	App        string
	Title      string
	Summary    string
}

// appID is the id of the App that made run: the implement App's for a run under its slug, and 0,
// another App's, for every other.
func (run fakeRun) appID() int64 {
	if run.App == verdictAppSlug {
		return verdictAppNumber
	}
	return 0
}

// fakePull is an open pull request of acme/widgets: its number, head branch and head commit, and
// whether its head is a fork's.
type fakePull struct {
	number int
	ref    string
	head   string
	fork   bool
}

// fakeStatus is one commit status GitHub holds at a head, newest last, with its creator's login.
type fakeStatus struct {
	ID      int64
	Head    string
	Context string
	State   string
	Creator string
}

// creatorID is the id of the account that created status: the App's bot's for a status under its
// login, and 0, another account's, for every other.
func (status fakeStatus) creatorID() int64 {
	if status.Creator == verdictAppLogin {
		return verdictBotNumber
	}
	return 0
}

// nodeID is status's global node id, which REST gives as node_id and GraphQL as a StatusContext's
// id: one value for one status, as GitHub answers both (REST's node_id of a status and GraphQL's id
// of the same context are one string).
func (status fakeStatus) nodeID() string {
	return "SC_" + strconv.FormatInt(status.ID, 10)
}

// fakeWrite is one write of a check run or a commit status the daemon made: the method, the path
// under the repository, the bearer and the body.
type fakeWrite struct {
	Method, Path, Bearer string
	Body                 map[string]any
}

// verdictGitHub is GitHub's REST API for acme/widgets as the writer of legion-verdict meets it: the
// check runs and the commit statuses of each head, created and updated by the daemon's writes; the
// open pull requests at a commit (GET /commits/{sha}/pulls), each of opened at its own head; a pull
// request read by number (GET /pulls/{number}) where pulls holds its answer; and each account's
// permission on the repository. Each write is recorded in order, requests counts every request it
// served, and calls names each, its method and its path, in the order it served them, with the time
// it came in callTimes. failCreates is how many of the next creates of a check run GitHub answers
// 502. limitOnce names, by its method and path, the one request GitHub answers with its rate limit
// the first time it comes (limited), limitBudget the budget that limit names, and limitedAt is when
// it did, limitReset when a primary limit ends. refuseTokenOnce names, by its method and path, the
// one request GitHub answers 401 the first time it comes (refusedToken), as it answers a token that
// was revoked or whose installation was removed.
type verdictGitHub struct {
	mu              sync.Mutex
	nextID          int64
	runs            []fakeRun
	statuses        []fakeStatus
	writes          []fakeWrite
	opened          []fakePull
	pulls           map[int]string
	requests        int
	calls           []string
	callTimes       []time.Time
	failCreates     int
	limitOnce       string
	limitBudget     string
	limitedAt       time.Time
	limitReset      time.Time
	refuseTokenOnce string
	tokenRefused    bool
}

func newVerdictGitHub() *verdictGitHub {
	return &verdictGitHub{nextID: 1000, pulls: map[int]string{}}
}

// pullsAtCommit is the open pull requests at commit as GitHub lists them (GET
// /commits/{sha}/pulls, with state and head): a fork's pull request is not among them, as it is
// not in GitHub's own list of a commit's pull requests.
func pullsAtCommit(commit string, pulls []fakePull) []map[string]any {
	listed := []map[string]any{}
	for _, pull := range pulls {
		if pull.head == commit && !pull.fork {
			listed = append(listed, map[string]any{"number": pull.number, "state": "open", "base": map[string]any{"ref": "main", "repo": map[string]any{"full_name": "acme/widgets"}},
				"head": map[string]any{"ref": pull.ref, "sha": pull.head, "repo": map[string]any{"full_name": "acme/widgets"}}})
		}
	}
	return listed
}

// runOutput is the title and summary of the output a write of a check run sent.
func runOutput(sent map[string]any) (title, summary string) {
	shown, _ := sent["output"].(map[string]any)
	title, _ = shown["title"].(string)
	summary, _ = shown["summary"].(string)
	return title, summary
}

func (g *verdictGitHub) serve(t *testing.T) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.served1(r)
		if g.limited(w, r) || g.refusedToken(w, r) {
			return
		}
		// acme/widgets, the rigs' verdict repository, and beta/gadgets, one of another owner, whose
		// heads the tests name apart from acme's.
		owner, path := "acme", ""
		var ok bool
		if path, ok = strings.CutPrefix(r.URL.Path, "/repos/acme/widgets"); !ok {
			owner = "beta"
			if path, ok = strings.CutPrefix(r.URL.Path, "/repos/beta/gadgets"); !ok {
				githubtest.Unexpected(t, w, r)
				return
			}
		}
		parts := strings.Split(strings.Trim(path, "/"), "/")
		answer := func(v any) {
			if err := json.NewEncoder(w).Encode(v); err != nil {
				t.Errorf("encode the fake's answer: %v", err)
			}
		}
		body := func() map[string]any {
			var sent map[string]any
			if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
				t.Errorf("decode %s %s: %v", r.Method, r.URL.Path, err)
			}
			g.writes = append(g.writes, fakeWrite{Method: r.Method, Path: path, Bearer: r.Header.Get("Authorization"), Body: sent})
			return sent
		}
		verdictBearer := "Bearer " + verdictToken(owner)
		switch {
		case r.Method == http.MethodGet && len(parts) == 2 && parts[0] == "pulls":
			number, _ := strconv.Atoi(parts[1])
			pull, known := g.pulls[number]
			if !known {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write([]byte(pull))
		case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "collaborators" && parts[2] == "permission":
			// a-writer and another-writer have write access, a-reader read access; every bot is an
			// App, which GitHub may give write access and names of type Bot, so the daemon never reads
			// it as a person.
			switch login := parts[1]; {
			case strings.HasSuffix(login, "[bot]"):
				answer(map[string]any{"permission": "write", "user": map[string]any{"login": login, "type": "Bot"}})
			case login == "a-writer" || login == "another-writer":
				answer(map[string]any{"permission": "write", "user": map[string]any{"login": login, "type": "User"}})
			case login == "a-reader":
				answer(map[string]any{"permission": "read", "user": map[string]any{"login": login, "type": "User"}})
			default:
				http.NotFound(w, r)
			}
		case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "commits" && parts[2] == "pulls":
			if r.Header.Get("Authorization") != "Bearer "+readToken(owner) {
				t.Errorf("the pull requests at %s were listed with %q, want the read token", parts[1], r.Header.Get("Authorization"))
			}
			answer(pullsAtCommit(parts[1], g.opened))
		case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "commits" && parts[2] == "check-runs":
			if r.Header.Get("Authorization") != verdictBearer {
				t.Errorf("the check runs of %s were listed with %q, want the verdict token", parts[1], r.Header.Get("Authorization"))
			}
			listed := []map[string]any{}
			for _, run := range g.runs {
				if run.Head == parts[1] && run.Name == r.URL.Query().Get("check_name") {
					listed = append(listed, map[string]any{"id": run.ID, "head_sha": run.Head, "name": run.Name, "status": "completed",
						"conclusion": run.Conclusion, "app": map[string]any{"id": run.appID(), "slug": run.App},
						"output": map[string]any{"title": run.Title, "summary": run.Summary}})
				}
			}
			answer(map[string]any{"total_count": len(listed), "check_runs": listed})
		case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "commits" && parts[2] == "statuses":
			listed := []map[string]any{}
			for i := len(g.statuses) - 1; i >= 0; i-- {
				if status := g.statuses[i]; status.Head == parts[1] {
					listed = append(listed, map[string]any{"id": status.ID, "node_id": status.nodeID(), "context": status.Context, "state": status.State,
						"creator": map[string]any{"login": status.Creator, "id": status.creatorID()}})
				}
			}
			answer(listed)
		case r.Method == http.MethodPost && path == "/check-runs" && g.failCreates > 0:
			body()
			g.failCreates--
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
		case r.Method == http.MethodPost && path == "/check-runs":
			sent := body()
			if r.Header.Get("Authorization") != verdictBearer {
				t.Errorf("a check run was created with %q, want the verdict token", r.Header.Get("Authorization"))
			}
			g.nextID++
			title, summary := runOutput(sent)
			run := fakeRun{ID: g.nextID, Head: fmt.Sprint(sent["head_sha"]), Name: fmt.Sprint(sent["name"]), Conclusion: fmt.Sprint(sent["conclusion"]), App: verdictAppSlug,
				Title: title, Summary: summary}
			g.runs = append(g.runs, run)
			w.WriteHeader(http.StatusCreated)
			answer(map[string]any{"id": run.ID, "head_sha": run.Head, "conclusion": run.Conclusion})
		case r.Method == http.MethodPatch && len(parts) == 2 && parts[0] == "check-runs":
			sent := body()
			id, _ := strconv.ParseInt(parts[1], 10, 64)
			at := slices.IndexFunc(g.runs, func(run fakeRun) bool { return run.ID == id })
			if at < 0 {
				http.NotFound(w, r)
				return
			}
			g.runs[at].Conclusion = fmt.Sprint(sent["conclusion"])
			g.runs[at].Title, g.runs[at].Summary = runOutput(sent)
			answer(map[string]any{"id": id, "conclusion": g.runs[at].Conclusion})
		case r.Method == http.MethodPost && len(parts) == 2 && parts[0] == "statuses":
			sent := body()
			g.nextID++
			status := fakeStatus{ID: g.nextID, Head: parts[1], Context: fmt.Sprint(sent["context"]), State: fmt.Sprint(sent["state"]), Creator: verdictAppLogin}
			g.statuses = append(g.statuses, status)
			w.WriteHeader(http.StatusCreated)
			answer(map[string]any{"id": status.ID, "node_id": status.nodeID(), "state": status.State})
		default:
			githubtest.Unexpected(t, w, r)
		}
	}
}

// legionRuns is every legion-verdict check run GitHub holds at head.
func (g *verdictGitHub) legionRuns(head string) []fakeRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(g.runs), func(run fakeRun) bool { return run.Head != head || run.Name != verdict.CheckName })
}

// recorded is every write the daemon made, in order.
func (g *verdictGitHub) recorded() []fakeWrite {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.writes)
}

// served is how many requests GitHub served.
func (g *verdictGitHub) served() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.requests
}

// served1 counts r as one request served and names it in calls, at the time it came; g.mu is held.
func (g *verdictGitHub) served1(r *http.Request) {
	g.requests++
	g.calls = append(g.calls, r.Method+" "+r.URL.Path)
	g.callTimes = append(g.callTimes, time.Now())
}

// limited answers r with GitHub's rate limit where r is limitOnce's request and none was answered
// so yet, and says whether it did; g.mu is held. With limitBudget empty it is the secondary limit,
// a 403 that asks for a wait of one second; with limitBudget naming a primary budget, core or
// graphql, it is a 403 with no request left in that budget until the reset, two to three seconds
// on at GitHub's whole seconds, which it keeps as limitReset.
func (g *verdictGitHub) limited(w http.ResponseWriter, r *http.Request) bool {
	if g.limitOnce == "" || r.Method+" "+r.URL.Path != g.limitOnce || !g.limitedAt.IsZero() {
		return false
	}
	g.limitedAt = time.Now()
	w.Header().Set("X-RateLimit-Remaining", "0")
	if g.limitBudget == "" {
		w.Header().Set("Retry-After", "1")
	} else {
		g.limitReset = time.Unix(g.limitedAt.Unix()+3, 0)
		w.Header().Set("X-RateLimit-Resource", g.limitBudget)
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(g.limitReset.Unix(), 10))
	}
	http.Error(w, `{"message":"API rate limit exceeded for installation ID 1."}`, http.StatusForbidden)
	return true
}

// refusedToken answers r 401 where r is refuseTokenOnce's request and none was answered so yet,
// and says whether it did; g.mu is held.
func (g *verdictGitHub) refusedToken(w http.ResponseWriter, r *http.Request) bool {
	if g.refuseTokenOnce == "" || r.Method+" "+r.URL.Path != g.refuseTokenOnce || g.tokenRefused {
		return false
	}
	g.tokenRefused = true
	http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
	return true
}

// firstCallAfterLimit is how long after the rate-limited answer GitHub was next asked anything,
// and whether it was.
func (g *verdictGitHub) firstCallAfterLimit() (time.Duration, bool) {
	at, called := g.firstCallAfterLimitTo("")
	g.mu.Lock()
	defer g.mu.Unlock()
	return at.Sub(g.limitedAt), called
}

// firstCallAfterLimitTo is when GitHub was first asked anything under the path prefix after the
// rate-limited answer, and whether it was.
func (g *verdictGitHub) firstCallAfterLimitTo(prefix string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i, at := range g.callTimes {
		_, path, _ := strings.Cut(g.calls[i], " ")
		if !g.limitedAt.IsZero() && at.After(g.limitedAt) && strings.HasPrefix(path, prefix) {
			return at, true
		}
	}
	return time.Time{}, false
}

// callsFrom is each request GitHub served from the from'th on, by its method and path.
func (g *verdictGitHub) callsFrom(from int) []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.calls[min(from, len(g.calls)):])
}

// verdictRig is a workflow runtime of the project CAPTURE that writes legion-verdict on acme/widgets
// as the verdict repository entries say, its writer running, its log kept, the leases it drops
// recorded, and the fake GitHub it writes on. Its handlers are the verdict facts, which the runtime
// runs with the workflow's own (openWorkflow). Its engine reads the steps of a Legion head's task
// for the writer (legionInputs) and applies no fact, except in a rig newStepsVerdictRig builds.
type verdictRig struct {
	pool   *store.Pool
	w      *workflowRuntime
	github *verdictGitHub
	logs   *syncBuffer
	minted *atomic.Int64
	forgot *forgottenLeases
	n      int

	// mu guards events, each write of legion-verdict the engine asked for ("write <head>") and each
	// merge-state read it asked for ("read <issue>, write pending <bool>"), in the order it asked,
	// in a rig newStepsVerdictRig builds.
	mu     sync.Mutex
	events []string
}

// forgottenLeases is a runtime's appauth.Forgetter that records each lease dropped, by its App role
// and owner.
type forgottenLeases struct {
	mu     sync.Mutex
	leases []string
}

func (f *forgottenLeases) Forget(role appauth.AppRole, owner string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.leases = append(f.leases, string(role)+" "+owner)
}

// dropped is each lease dropped so far, by its App role and owner.
func (f *forgottenLeases) dropped() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.leases)
}

// newVerdictRig builds a verdictRig over the store seed fills, minting with tokens, or with
// verdictLeases where tokens is nil. wrap, where given, builds the fake's handler around the rig's
// verdictGitHub and its own handler, for a test that serves more of GitHub.
func newVerdictRig(t *testing.T, tokens appauth.Tokens, entries []config.VerdictRepository, seed func(*testing.T, *store.Pool),
	wrap ...func(*verdictGitHub, http.HandlerFunc) http.HandlerFunc) *verdictRig {
	t.Helper()
	return buildVerdictRig(t, tokens, entries, seed, func(rig *verdictRig, w *workflowRuntime) {
		w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
			ReviewAppLogin: w.reviewAppLogin}, w.log)
		w.handlers = []intake.Handler{verdictFacts{w: w}}
	}, wrap...)
}

// newStepsVerdictRig is newVerdictRig whose engine applies every fact with the verdict facts, as
// the daemon's workflow does (openWorkflow): it asks the writer for each write a review step's
// verdict or a check state asks for (workflow.Config.WriteVerdict, queueVerdictWrite), and records
// each merge-state read it asks for, with whether the issue's write is still pending then, in place
// of the read (rig.events).
func newStepsVerdictRig(t *testing.T, seed func(*testing.T, *store.Pool)) *verdictRig {
	t.Helper()
	return buildVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, func(rig *verdictRig, w *workflowRuntime) {
		w.engine = workflow.New(record.NewStore(), workflow.Config{Project: "CAPTURE", Repositories: testRepositories,
			ReviewAppLogin: w.reviewAppLogin,
			WriteVerdict: func(issue, repo string, number int, head string) {
				rig.event("write " + head)
				w.queueVerdictWrite(issue, repo, number, head)
			},
			ReadMergeState: func(key string) {
				rig.event(fmt.Sprintf("read %s, write pending %t", key, !w.verdicts.idle()))
			}}, w.log)
		w.handlers = []intake.Handler{w.engine, verdictFacts{w: w}}
	})
}

// event records what the engine asked for, in order.
func (rig *verdictRig) event(what string) {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	rig.events = append(rig.events, what)
}

// asked is each write and read the engine asked for so far, in order.
func (rig *verdictRig) asked() []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.events)
}

// buildVerdictRig builds a verdictRig whose runtime configure gives its engine and its handlers.
func buildVerdictRig(t *testing.T, tokens appauth.Tokens, entries []config.VerdictRepository, seed func(*testing.T, *store.Pool),
	configure func(*verdictRig, *workflowRuntime), wrap ...func(*verdictGitHub, http.HandlerFunc) http.HandlerFunc) *verdictRig {
	t.Helper()
	rig := &verdictRig{pool: isolatedOutboxPool(t), github: newVerdictGitHub(), logs: &syncBuffer{}, minted: &atomic.Int64{}, forgot: &forgottenLeases{}}
	if tokens == nil {
		tokens = verdictLeases{minted: rig.minted}
	}
	seed(t, rig.pool)
	handle := rig.github.serve(t)
	for _, around := range wrap {
		handle = around(rig.github, handle)
	}
	api := githubtest.Server(t, githubtest.Spec{Handle: handle})
	log := slog.New(slog.NewJSONHandler(rig.logs, nil))
	w := &workflowRuntime{
		pool: rig.pool, records: projectRecords{Store: record.NewStore(), project: "CAPTURE"}, repositories: servedAcme(),
		tokens: tokens, forget: rig.forgot, dispatchProject: "CAPTURE", log: log, githubAPI: api, reviewAppLogin: "legion-reviewer[bot]",
		verdicts: newVerdictWriter(entries, verdictAppID, verdictTokensOf(tokens), log),
	}
	configure(rig, w)
	rig.w = w
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.writeVerdicts(ctx)
	return rig
}

// apply applies fact through the rig's handlers under an event id of its own.
func (rig *verdictRig) apply(t *testing.T, fact intake.Fact) {
	t.Helper()
	rig.n++
	applyFact(t, rig.pool, "test", fmt.Sprintf("verdict-%d", rig.n), fact, rig.w.handlers...)
}

// review applies fact, a webhook's review, as intake delivers it: with its author's write access
// read from GitHub by the daemon's own reader (reviewerCanWrite, which the fake answers) for a
// review that decides (intake's resolveReviewPermission), and with none for every other.
func (rig *verdictRig) review(t *testing.T, fact intake.Fact) {
	t.Helper()
	canWrite := func(review intake.PullRequestReview) bool {
		t.Helper()
		ok, err := rig.w.reviewerCanWrite(context.Background(), review)
		if err != nil {
			t.Fatalf("read %s's permission: %v", review.Author, err)
		}
		return ok
	}
	switch review := fact.(type) {
	case intake.PullRequestReview:
		if review.Decides() {
			review.AuthorCanWrite = canWrite(review)
		}
		fact = review
	case intake.OutsideReview:
		if review.Decides() {
			review.AuthorCanWrite = canWrite(review.PullRequestReview)
		}
		fact = review
	default:
		t.Fatalf("%T is no review", fact)
	}
	rig.apply(t, fact)
}

// written waits until the writer holds no write queued or running.
func (rig *verdictRig) written(t *testing.T) {
	t.Helper()
	testwait.Eventually(t, "the writer of legion-verdict to hold no write", func() bool { return rig.w.verdicts.idle() })
}

// idle is whether the writer holds no write queued or being made.
func (v *verdictWriter) idle() bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.queue) == 0 && len(v.swept) == 0 && v.running == 0
}

// writeLines is every legion_verdict_write line the rig logged.
func (rig *verdictRig) writeLines(t *testing.T) []map[string]any {
	t.Helper()
	return loggedMessages(t, rig.logs.String(), "legion_verdict_write")
}

// inStore runs fn in one transaction of the store, failing the test on its error: a seed writes
// rows of the verdict tables straight in, as an earlier run of the daemon recorded them, and a
// check reads them back.
func inStore(t *testing.T, pool *store.Pool, fn func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error { return fn(ctx, tx) }); err != nil {
		t.Fatalf("the store: %v", err)
	}
}

// verdictWrites is every write of legion-verdict the store records on acme/widgets at head.
func verdictWrites(t *testing.T, pool *store.Pool, head string) []store.VerdictWrite {
	t.Helper()
	var writes []store.VerdictWrite
	inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		writes, err = store.VerdictWritesTx(ctx, tx, widgets, head)
		return err
	})
	return writes
}

// verdictReviews is every review the store records of acme/widgets' pull request number.
func verdictReviews(t *testing.T, pool *store.Pool, number int) []store.VerdictReview {
	t.Helper()
	var reviews []store.VerdictReview
	inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		reviews, err = store.VerdictReviewsTx(ctx, tx, widgets, number)
		return err
	})
	return reviews
}

// nothingSeeded seeds no issue.
func nothingSeeded(*testing.T, *store.Pool) {}

// captureInReview seeds CAPTURE-1 in reviewing, its pull request 86 at code on legion/CAPTURE-1.
func captureInReview(t *testing.T, pool *store.Pool) {
	t.Helper()
	seedCapture(t, pool, phase.Reviewing, "needs_review")
}

// The outside pull request 90 of acme/widgets, on a branch no issue owns, at head out-1.
var outsideOpened = intake.OutsidePullRequest{Repo: "acme/widgets", Number: 90, Branch: "feature/faster-builds", HeadSHA: "out-1"}

// outsideReview is a webhook's review of pull request 90 at out-1, as GitHub delivers it: its
// author's write access is the daemon's to read (verdictRig.review).
func outsideReview(id int64, author, state string) intake.OutsideReview {
	return intake.OutsideReview{PullRequestReview: intake.PullRequestReview{Repo: "acme/widgets", Number: 90, ID: id, State: state,
		CommitID: "out-1", HeadSHA: "out-1", Author: author, SubmittedAt: time.Date(2026, 11, 21, 6, 0, int(id), 0, time.UTC)}}
}

// captureReview is a webhook's review of CAPTURE-1's pull request 86 at code by author.
func captureReview(id int64, author, state string) intake.PullRequestReview {
	return intake.PullRequestReview{Repo: "acme/widgets", Number: 86, ID: id, State: state, CommitID: "code", HeadSHA: "code",
		Author: author, SubmittedAt: time.Date(2026, 11, 21, 6, 0, int(id), 0, time.UTC)}
}

// On a head no Legion issue owns, of a verdict repository whose entry names a ci_reviewer, the
// CI reviewer's APPROVED at H writes success and its CHANGES_REQUESTED failure, and a person's
// CHANGES_REQUESTED after the CI reviewer's approval writes failure, turning that run over. A review
// by an App's bot that is not the CI reviewer writes nothing, whatever access GitHub gives it, and
// an approval by a person, an account with write access, writes success. Every write is made with
// the verdict token, recorded in the store and in one legion_verdict_write line.
func TestLegionVerdictOnAnOutsideHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reviews []intake.OutsideReview
		want    []string
	}{
		{"the CI reviewer approves", []intake.OutsideReview{outsideReview(1, ciReviewer, "approved")}, []string{"success"}},
		{"the CI reviewer asks for changes", []intake.OutsideReview{outsideReview(1, ciReviewer, "changes_requested")}, []string{"failure"}},
		{"a person asks for changes after the CI reviewer's approval", []intake.OutsideReview{
			outsideReview(1, ciReviewer, "approved"), outsideReview(2, "a-writer", "changes_requested")}, []string{"success", "failure"}},
		{"a bot that is not the CI reviewer", []intake.OutsideReview{outsideReview(1, "another-bot[bot]", "approved")}, nil},
		{"a person approves", []intake.OutsideReview{outsideReview(1, "a-writer", "approved")}, []string{"success"}},
		{"an account with no write access approves", []intake.OutsideReview{outsideReview(1, "a-reader", "approved")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
			rig.apply(t, outsideOpened)
			var concluded []string
			for _, review := range tc.reviews {
				rig.review(t, review)
				rig.written(t)
				if runs := rig.github.legionRuns("out-1"); len(runs) == 1 {
					concluded = append(concluded, runs[0].Conclusion)
				} else if len(runs) > 1 {
					t.Fatalf("legion-verdict runs on out-1 = %+v, want one at most", runs)
				}
			}
			if !slices.Equal(slices.Compact(concluded), tc.want) {
				t.Fatalf("legion-verdict on out-1 concluded %v after each review, want %v", concluded, tc.want)
			}
			if tc.want == nil {
				return
			}
			recorded := verdictWrites(t, rig.pool, "out-1")
			lines := rig.writeLines(t)
			if len(recorded) != len(tc.want) || len(lines) != len(tc.want) || lines[0]["head"] != "out-1" || lines[0]["head_kind"] != headOutside {
				t.Fatalf("the store records %+v and the log %v, want one write for each conclusion of out-1", recorded, lines)
			}
		})
	}
}

// A pull request on a branch that is no issue's branch is recorded with its head and its
// reviews.
func TestLegionVerdictRecordsAnOutsidePullRequestWithItsHeadAndReviews(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, "a-writer", "approved"))
	rig.written(t)
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		pr, found, err := store.OutsidePullRequestTx(ctx, tx, widgets, 90)
		if err != nil {
			return err
		}
		if !found || pr.Head != "out-1" {
			t.Errorf("the outside pull request 90 reads %+v (found %v), want it at out-1", pr, found)
		}
		return nil
	})
	if reviews := verdictReviews(t, rig.pool, 90); len(reviews) != 1 || reviews[0].Head != "out-1" || reviews[0].Author != "a-writer" ||
		!reviews[0].AuthorCanWrite || reviews[0].State != "approved" || reviews[0].GitHubID != 1 {
		t.Errorf("the reviews of pull request 90 read %+v, want the person's approval at out-1", reviews)
	}
}

// GitHub's dismissal of a review is how a maintainer takes back a mistaken approval. A person's
// approval of the outside pull request 90 at out-1 writes success; its dismissal is recorded under
// the review's id, and the run turns to failure, since no verdict stands at out-1 once the approval
// is withdrawn. The CI reviewer's approval, dismissed, turns its success to failure the same way.
func TestLegionVerdictADismissedApprovalTakesItsSuccessBack(t *testing.T) {
	t.Parallel()
	for _, author := range []string{"a-writer", ciReviewer} {
		t.Run(author, func(t *testing.T) {
			rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
			rig.apply(t, outsideOpened)
			rig.review(t, outsideReview(1, author, "approved"))
			rig.written(t)
			if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
				t.Fatalf("legion-verdict runs on out-1 = %+v, want one at success: the case's premise", runs)
			}
			rig.apply(t, intake.ReviewDismissed{Repo: "acme/widgets", Number: 90, ID: 1, CommitID: "out-1", Author: author})
			rig.written(t)
			if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "failure" {
				t.Fatalf("legion-verdict runs on out-1 after the dismissal = %+v, want the one run turned to failure", runs)
			}
			reviews := verdictReviews(t, rig.pool, 90)
			if len(reviews) != 2 || reviews[1].GitHubID != 1 || reviews[1].State != verdict.StateDismissed || reviews[1].Head != "out-1" {
				t.Fatalf("the reviews of pull request 90 read %+v, want the approval and then its dismissal under id 1", reviews)
			}
		})
	}
}

// A closed pull request decides nothing (decideRecorded). The outside pull request 90 closes at
// out-1, where no other pull request stands, and a person's approval of out-1 that is delivered
// after the closing writes no success there. No run or status of the App stands on out-1, so
// nothing is written.
func TestLegionVerdictALateApprovalOfAClosedPullRequestWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.apply(t, outsideOpened)
	closed := outsideOpened
	closed.Closed, closed.UpdatedAt = true, time.Date(2026, 11, 21, 7, 0, 0, 0, time.UTC)
	rig.apply(t, closed)
	rig.review(t, outsideReview(1, "a-writer", "approved"))
	rig.written(t)
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none: a closed pull request decides nothing at its head", writes)
	}
	if reviews := verdictReviews(t, rig.pool, 90); len(reviews) != 1 || reviews[0].State != "approved" || reviews[0].Head != "out-1" {
		t.Fatalf("the reviews of pull request 90 read %+v, want the late approval recorded at out-1: the case's premise", reviews)
	}
}

// otherProjectsLine is what a daemon logs, once per pull request, of a legion/<KEY> head of
// another project on one of its verdict repositories.
const otherProjectsLine = "verdict: the head is another project's issue branch, of whose steps this daemon holds none, so no verdict stands there"

// A legion/<KEY> head of another project on a verdict repository holds no verdict here, since this
// daemon holds no step of KEY's issue, and one line once per pull request says why. A review of that
// pull request is recorded as every deciding review of a verdict repository is: whether it counts
// is decided from the pull request's head branch where a head is decided, not from what this
// process has logged. So the review is recorded, and with no run or status of the App on the head
// nothing is written there.
func TestLegionVerdictAnotherProjectsIssueHeadIsLoggedNotWritten(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.github.mu.Lock()
	rig.github.pulls[91] = `{"number":91,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/OTHER-1","sha":"other-2","repo":{"full_name":"acme/widgets"}}}`
	rig.github.mu.Unlock()
	rig.apply(t, intake.PullRequestOpened{Repo: "acme/widgets", Number: 91, Branch: "legion/OTHER-1", HeadSHA: "other-1", Base: "main"})
	rig.apply(t, intake.PullRequestSynchronized{Repo: "acme/widgets", Number: 91, Branch: "legion/OTHER-1", Before: "other-1", HeadSHA: "other-2"})
	rig.review(t, intake.OutsideReview{PullRequestReview: intake.PullRequestReview{Repo: "acme/widgets", Number: 91, ID: 5, State: "approved",
		CommitID: "other-2", HeadSHA: "other-2", Author: "a-writer"}})
	rig.written(t)
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none on another project's issue branch", writes)
	}
	if reviews := verdictReviews(t, rig.pool, 91); len(reviews) != 1 || reviews[0].GitHubID != 5 || reviews[0].Head != "other-2" {
		t.Fatalf("the reviews recorded of pull request 91 = %+v, want the approval at other-2", reviews)
	}
	lines := loggedMessages(t, rig.logs.String(), otherProjectsLine)
	if len(lines) != 1 || lines[0]["repository"] != "acme/widgets" || lines[0]["pull_request"] != float64(91) || lines[0]["issue"] != "OTHER-1" {
		t.Fatalf("lines = %v, want one naming the pull request and the other project's issue", lines)
	}
}

// A daemon whose configuration names no verdict repository writes
// legion-verdict nowhere, mints no verdict token, records nothing of an outside pull request, a
// review or a merge group, and makes no GitHub call for any of them, whatever facts reach it: an
// outside pull request and its approvals, a person's request for changes of a Legion head, and a
// merge group asking for its checks. Its sweep does nothing either.
func TestNoVerdictRepositoryWritesNothing(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, nil, captureInReview)
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, ciReviewer, "approved"))
	rig.review(t, outsideReview(2, "a-writer", "approved"))
	// The workflow reads the author's write access of a review of a recorded pull request for its
	// own round, so the review arrives with it, read before this test began.
	refusal := captureReview(3, "a-writer", "changes_requested")
	refusal.AuthorCanWrite = true
	rig.apply(t, refusal)
	rig.apply(t, intake.MergeGroup{Repo: "acme/widgets", Number: 90, Action: "checks_requested", HeadSHA: "group-90"})
	rig.written(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rig.w.tickVerdictSweep(ctx)
	rig.w.sweepVerdicts(context.Background())
	rig.written(t)
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none with no verdict repository", writes)
	}
	if minted := rig.minted.Load(); minted != 0 {
		t.Fatalf("the writer minted %d verdict tokens, want none with no verdict repository", minted)
	}
	if reviews := append(verdictReviews(t, rig.pool, 90), verdictReviews(t, rig.pool, 86)...); len(reviews) != 0 {
		t.Fatalf("the reviews recorded = %+v, want none with no verdict repository", reviews)
	}
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if pr, found, err := store.OutsidePullRequestTx(ctx, tx, widgets, 90); err != nil || found {
			t.Errorf("the outside pull request 90 reads %+v (found %v, %v), want none recorded", pr, found, err)
		}
		return nil
	})
	if got := rig.github.served(); got != 0 {
		t.Fatalf("GitHub served %d requests, want none with no verdict repository", got)
	}
}

// tokenModeLine is what the writer logs, once, when the implement App mints no verdict token.
const tokenModeLine = "verdict: legion-verdict is not written: the implement App mints no verdict token (token mode)"

// A daemon in token mode mints no verdict token (appauth.ErrNoVerdictToken), so it writes nothing
// and says why once, however many verdicts it holds.
func TestLegionVerdictTokenModeWritesNothingAndSaysWhyOnce(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, tokenModeTokens{}, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, ciReviewer, "approved"))
	rig.review(t, outsideReview(2, ciReviewer, "changes_requested"))
	rig.written(t)
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none in token mode", writes)
	}
	if lines := loggedMessages(t, rig.logs.String(), tokenModeLine); len(lines) != 1 {
		t.Fatalf("token-mode lines = %v, want one", lines)
	}
}

// A legion-verdict check run and a commit status of the implement App at a head, which the
// daemon's record does not hold, get the daemon's own conclusion over them: the run updated to it,
// and a status of the daemon's own with the same state set over the status. Each write is in the
// record and in a legion_verdict_write line naming the foreign id. A run of another App is left
// alone.
func TestLegionVerdictWritesItsConclusionOverAForeignRunAndStatus(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.github.mu.Lock()
	rig.github.runs = append(rig.github.runs,
		fakeRun{ID: 500, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug},
		fakeRun{ID: 501, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: "github-actions"})
	rig.github.statuses = append(rig.github.statuses, fakeStatus{ID: 600, Head: "out-1", Context: verdict.CheckName, State: "success", Creator: verdictAppLogin})
	rig.github.mu.Unlock()
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, ciReviewer, "changes_requested"))
	rig.written(t)
	runs := rig.github.legionRuns("out-1")
	if len(runs) != 2 || runs[0].ID != 500 || runs[0].Conclusion != "failure" || runs[1].ID != 501 || runs[1].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want the App's foreign run 500 at failure, another App's left alone, and no new run", runs)
	}
	rig.github.mu.Lock()
	statuses := slices.Clone(rig.github.statuses)
	rig.github.mu.Unlock()
	if len(statuses) != 2 || statuses[1].State != "failure" || statuses[1].Context != verdict.CheckName {
		t.Fatalf("statuses on out-1 = %+v, want a newer legion-verdict status of the daemon's own concluding failure", statuses)
	}
	recorded := verdictWrites(t, rig.pool, "out-1")
	if len(recorded) != 2 || recorded[0].Kind != store.VerdictWriteCheckRun || recorded[0].GitHubID != 500 || recorded[0].ForeignID != 500 ||
		recorded[1].Kind != store.VerdictWriteStatus || recorded[1].GitHubID != statuses[1].ID || recorded[1].ForeignID != 600 {
		t.Fatalf("the store records %+v, want the run written over 500 and the status written over 600", recorded)
	}
	lines := rig.writeLines(t)
	if len(lines) != 2 || lines[0]["foreign_id"] != float64(500) || lines[1]["foreign_id"] != float64(600) || lines[1]["kind"] != "status" {
		t.Fatalf("legion_verdict_write lines = %v, want one per write, each naming its foreign id", lines)
	}
}

// Before the review steps' verdicts pass it, no approval passes a head a Legion issue
// owns: a person's approval and the CI reviewer's approval of CAPTURE-1's head code write nothing
// there, and a run of the App that shows success there is turned to failure by the writers' sweep,
// since no verdict stands there. A person's request for changes of the head still refuses it,
// and writes failure. The merge queue's group of that pull request gets failure too.
func TestALegionHeadGetsNoSuccessBeforeTheStepVerdicts(t *testing.T) {
	t.Parallel()
	t.Run("approvals write nothing", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview)
		rig.review(t, captureReview(1, "a-writer", "approved"))
		rig.review(t, captureReview(2, ciReviewer, "approved"))
		rig.written(t)
		if writes := rig.github.recorded(); len(writes) != 0 {
			t.Fatalf("writes = %+v, want none: no approval passes a Legion head", writes)
		}
		if reviews := verdictReviews(t, rig.pool, 86); len(reviews) != 2 {
			t.Fatalf("the reviews recorded of pull request 86 = %+v, want both, which a later refusal is read beside", reviews)
		}
	})
	t.Run("a foreign success turns to failure, and the group gets failure", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview, openCapture)
		rig.review(t, captureReview(1, "a-writer", "approved"))
		rig.foreign([]fakeRun{{ID: 700, Head: "code", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug}}, nil)
		rig.sweep.queued(86, "group-86")
		rig.swept(t)
		if runs := rig.github.legionRuns("code"); len(runs) != 1 || runs[0].ID != 700 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on code = %+v, want the App's run 700 turned to failure", runs)
		}
		groupConcluded(t, rig.github, rig.pool, "group-86", "failure")
	})
	t.Run("a person's request for changes writes failure", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview)
		rig.review(t, captureReview(1, "a-writer", "changes_requested"))
		rig.written(t)
		if runs := rig.github.legionRuns("code"); len(runs) != 1 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on code = %+v, want one concluding failure", runs)
		}
		if lines := rig.writeLines(t); len(lines) != 1 || lines[0]["head_kind"] != headLegion {
			t.Fatalf("legion_verdict_write lines = %v, want one of a Legion head", lines)
		}
		rig.review(t, captureReview(2, "a-writer", "approved"))
		rig.written(t)
		if runs := rig.github.legionRuns("code"); len(runs) != 1 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on code after the person's approval = %+v, want the run left at failure: no approval passes a Legion head", runs)
		}
	})
}

// A pull request on a task's branch of a Legion issue, legion/<KEY>.<slug>, is a Legion head for
// legion-verdict, though intake delivers its opening as an outside pull request's sighting, as it
// does on every daemon (claim.BranchIssue answers the issue's own branch alone). So its sighting is
// not recorded as an outside pull request's, and a person's approval of its head writes nothing:
// no approval passes a Legion head.
func TestLegionVerdictATaskBranchIsALegionHead(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview)
	rig.github.mu.Lock()
	rig.github.pulls[95] = `{"number":95,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/CAPTURE-1.d","sha":"task-1","repo":{"full_name":"acme/widgets"}}}`
	rig.github.mu.Unlock()
	rig.apply(t, intake.OutsidePullRequest{Repo: "acme/widgets", Number: 95, Branch: "legion/CAPTURE-1.d", HeadSHA: "task-1"})
	approval := outsideReview(1, "a-writer", "approved")
	approval.Number, approval.CommitID, approval.HeadSHA = 95, "task-1", "task-1"
	rig.review(t, approval)
	rig.written(t)
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none: no approval passes a task's head", writes)
	}
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if pr, found, err := store.OutsidePullRequestTx(ctx, tx, widgets, 95); err != nil || found {
			t.Errorf("the outside pull request 95 reads %+v (found %v, %v), want none: a task's branch is a Legion head's", pr, found, err)
		}
		return nil
	})
}

// A fork's pull request is an outside one whatever its branch is named: its sighting on a task's
// branch name is recorded as an outside pull request's at its head, as the sweep and a read of
// GitHub record one.
func TestLegionVerdictAForksSightingOnATaskBranchIsRecorded(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, captureInReview)
	rig.apply(t, intake.OutsidePullRequest{Repo: "acme/widgets", Number: 96, Branch: "legion/CAPTURE-1.d", HeadSHA: "fork-2", Fork: true})
	inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if pr, found, err := store.OutsidePullRequestTx(ctx, tx, widgets, 96); err != nil || !found || pr.Head != "fork-2" {
			t.Errorf("the outside pull request 96 reads %+v (found %v, %v), want it at fork-2", pr, found, err)
		}
		return nil
	})
}

// A refusal at a head beats every approval at that head, and a check run belongs to a commit,
// so two open pull requests at one commit share one legion-verdict. Outside pull requests 90 and
// 93 stand at out-1: the CI reviewer's approval of 90 writes success, and a person's request for
// changes of 93 at the same commit turns that run to failure, however 90's own verdict is decided
// after it.
func TestLegionVerdictARefusalOfOnePullRequestAtAHeadBeatsAnotherOnesVerdict(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
	rig.github.mu.Lock()
	rig.github.opened = []fakePull{{number: 90, ref: "feature/faster-builds", head: "out-1"}, {number: 93, ref: "feature/other", head: "out-1"}}
	rig.github.mu.Unlock()
	rig.apply(t, outsideOpened)
	rig.apply(t, intake.OutsidePullRequest{Repo: "acme/widgets", Number: 93, Branch: "feature/other", HeadSHA: "out-1"})
	rig.review(t, outsideReview(1, ciReviewer, "approved"))
	rig.written(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want one concluding success", runs)
	}
	refusal := outsideReview(2, "a-writer", "changes_requested")
	refusal.Number = 93
	rig.review(t, refusal)
	rig.written(t)
	rig.review(t, outsideReview(3, ciReviewer, "approved"))
	rig.written(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "failure" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want the one run at failure: 93's refusal at out-1 beats 90's approval there", runs)
	}
}

// A refusal's write keeps its pull request's own failure where GitHub does not let the other pull
// requests at the head be read only where the record holds that pull request's head as the
// repository's own: such a pull request is one of those a head is decided over wherever it
// stands. A fork's is not where a pull request of the repository's own branch stands at its head,
// and which is the case needs the list, so its write fails, writes nothing, and leaves the head to
// the sweep. Fork 99 stands at out-1, the head of the outside pull request 90, which the CI
// reviewer approved and the daemon wrote success on; a person refuses one of them, and GitHub
// answers the read of the pull requests at out-1 401.
func TestLegionVerdictAFailedReadKeepsOnlyARefusalOfTheRepositorysOwnHead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refused int
		want    string
	}{
		{"a fork's", 99, "success"},
		{"the repository's own", 90, "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedApprovedOutside(sweptHead{widgets, 90, "out-1"}))
			rig.github.mu.Lock()
			rig.github.opened = []fakePull{{number: 90, ref: "feature/faster-builds", head: "out-1"}, {number: 99, ref: "feature/c", head: "out-1", fork: true}}
			rig.github.pulls[99] = `{"number":99,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"feature/c","sha":"out-1","repo":{"full_name":"stranger/widgets"}}}`
			rig.github.mu.Unlock()
			rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
			rig.written(t)
			rig.github.mu.Lock()
			rig.github.refuseTokenOnce = "GET /repos/acme/widgets/commits/out-1/pulls"
			rig.github.mu.Unlock()
			refusal := outsideReview(2, "a-writer", "changes_requested")
			refusal.Number = tc.refused
			rig.review(t, refusal)
			rig.written(t)
			if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != tc.want {
				t.Fatalf("legion-verdict runs on out-1 = %+v, want the one run at %s", runs, tc.want)
			}
			if failed := loggedMessages(t, rig.logs.String(), verdictWriteFailed); tc.want == "success" && len(failed) != 1 {
				t.Fatalf("the writer logged %v, want one failed write: the fork's write leaves out-1 to the sweep", failed)
			}
		})
	}
}

// A merge-state read of an issue waits while a write of legion-verdict asked for on its head is
// queued or being made, and goes on once it ends; one past the writer's bound goes on with the
// write still pending, and answers so. A read of another issue, or of none, waits on nothing.
func TestAMergeStateReadWaitsForItsIssuesVerdictWrite(t *testing.T) {
	t.Parallel()
	writer := newVerdictWriter([]config.VerdictRepository{widgetsEntry}, verdictAppID, nil, slog.New(slog.DiscardHandler))
	writer.add(verdictTarget{issue: "CAPTURE-1", repository: widgets, number: 86, head: "code"})
	if ended, err := writer.await(context.Background(), ghrepo.Repository.Owner, "CAPTURE-2"); !ended || err != nil {
		t.Fatalf("await of another issue = %v, %v; want it to wait on nothing", ended, err)
	}
	waited := make(chan bool, 1)
	go func() {
		ended, _ := writer.await(context.Background(), ghrepo.Repository.Owner, "CAPTURE-2", "CAPTURE-1")
		waited <- ended
	}()
	if testwait.Holds(50*time.Millisecond, 5*time.Millisecond, func() bool { return len(waited) > 0 }) {
		t.Fatal("the read went on while its issue's write was queued")
	}
	target, ok, _ := writer.next(ghrepo.Repository.Owner)
	if !ok {
		t.Fatal("the writer took no write")
	}
	writer.done(target)
	if ended := <-waited; !ended {
		t.Fatal("the read answered that it went on past the bound, want it ended by the write")
	}
	writer.bound = 20 * time.Millisecond
	writer.add(verdictTarget{issue: "CAPTURE-1", repository: widgets, number: 86, head: "code-2"})
	if ended, err := writer.await(context.Background(), ghrepo.Repository.Owner, "CAPTURE-1"); ended || err != nil {
		t.Fatalf("await past the bound = %v, %v; want false and no error", ended, err)
	}
}
