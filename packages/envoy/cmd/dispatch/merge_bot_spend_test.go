package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// spendToken is the installation token the spend rig's GitHub mints for its one installation, 1.
const spendToken = "ghs_spend"

// spendRig is a Dispatch built as main builds it against a GitHub of one installation. It counts
// the merge bot's calls charged to that installation as the rate counter tells them
// (githubrate.Counter.SetRecorder), the same calls envoy_dispatch_github_requests_total counts
// under caller merge_bot; the listings of a commit's check runs; the asks for a commit's pull
// requests; and the GitHub proxy's reads of acme/widgets#1, the path an agent's gh call takes
// through Dispatch.
type spendRig struct {
	database                               *store.Store
	boot                                   bootConfig
	app                                    *routes.AppContext
	charged, listings, proxied, pullsAsked atomic.Int64
	handler                                http.Handler

	mu sync.Mutex
	// sent is every request made with the installation's token, as "METHOD path".
	sent []string
}

// sentSince is the requests made with the installation's token after the first from of them.
func (rig *spendRig) sentSince(from int) []string {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return slices.Clone(rig.sent[from:])
}

func (rig *spendRig) sentCount() int {
	rig.mu.Lock()
	defer rig.mu.Unlock()
	return len(rig.sent)
}

func newSpendRig(t *testing.T) *spendRig {
	t.Helper()
	rig := &spendRig{database: storetest.Open(t)}
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into projects (key, name, default_assignee) values ('SPEND', 'SPEND', 'alice')`); err != nil {
		t.Fatalf("seed the project: %v", err)
	}
	server := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/installation"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "app_slug": "dispatch-test",
				"permissions": map[string]string{"contents": "read", "checks": "read", "pull_requests": "read", "metadata": "read"}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"token": spendToken, "expires_at": time.Now().Add(time.Hour)})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprint(w, `{"total_count":0,"check_runs":[]}`)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/pulls") && strings.Contains(r.URL.Path, "/commits/"):
			fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && r.URL.Path == "/repos/acme/widgets/pulls/1":
			fmt.Fprint(w, `{"number":1,"state":"open"}`)
		case r.Method == http.MethodGet && strings.Count(r.URL.Path, "/") == 3 && strings.HasPrefix(r.URL.Path, "/repos/"):
			name := strings.TrimPrefix(r.URL.Path, "/repos/")
			owner, repo, _ := strings.Cut(name, "/")
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": repo, "full_name": name, "default_branch": "main",
				"private": true, "owner": map[string]any{"login": owner}})
		default:
			w.WriteHeader(http.StatusNotFound)
			fmt.Fprint(w, `{"message":"Not Found"}`)
		}
	}, Record: func(r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+spendToken {
			return
		}
		rig.mu.Lock()
		rig.sent = append(rig.sent, r.Method+" "+r.URL.Path)
		rig.mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			rig.listings.Add(1)
		}
		if r.URL.Path == "/repos/acme/widgets/pulls/1" {
			rig.proxied.Add(1)
		}
		if strings.Contains(r.URL.Path, "/commits/") && strings.HasSuffix(r.URL.Path, "/pulls") {
			rig.pullsAsked.Add(1)
		}
	}})
	counter := githubrate.NewCounter()
	counter.SetRecorder(func(call githubrate.Call) {
		if call.Caller == mergebot.GitHubCaller && call.Installation == "1" {
			rig.charged.Add(1)
		}
	})
	_, pemText := githubtest.Key(t)
	rig.boot = resolveWith(t, map[string]string{"DISPATCH_GITHUB_API_BASE": server.URL})
	appCtx, err := appContextFor(t, rig.boot, routes.AppContextOptions{
		Store: rig.database, App: &auth.AppConfig{ID: 4242, ClientID: "Iv1.spend", PEM: pemText}, GitHubRate: counter,
		Events: events.NewBroker(), Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	rig.app = appCtx
	handler, background := routes.New(appCtx)
	rig.handler = handler
	t.Cleanup(func() {
		testwait.Returns(t, "the router's background work to end once the test's lifetime ended", background.Wait)
	})
	return rig
}

// call serves a request of the signed-in person the dashboard sends from its own origin.
func (rig *spendRig) call(t *testing.T, method, path, body string, want int) []byte {
	t.Helper()
	request := signedIn(t, httptest.NewRequest(method, "http://dispatch.test"+path, strings.NewReader(body)), dispatchTestLogin)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != want {
		t.Fatalf("%s %s: status %d, want %d: %s", method, path, response.Code, want, response.Body.String())
	}
	return response.Body.Bytes()
}

// issue creates an issue of repo whose Verification document is verification of the issue's key,
// written while the package creates the next manifest version's elements, so a check may name
// branches. It answers the issue's key and the document's id.
func (rig *spendRig) issue(t *testing.T, repo string, verification func(key string) string) (string, string) {
	t.Helper()
	var issue struct{ Key string }
	if err := json.Unmarshal(rig.call(t, http.MethodPost, "/api/v1/issues",
		fmt.Sprintf(`{"project":"SPEND","title":"A stack in %s","spec":"A stack.\n","repo":%q}`, repo, repo), http.StatusCreated), &issue); err != nil {
		t.Fatalf("decode the issue: %v", err)
	}
	document, err := json.Marshal(map[string]string{"name": "verification.md", "content": verification(issue.Key)})
	if err != nil {
		t.Fatal(err)
	}
	restore := pmdoc.CreateStagedForTest()
	created := rig.call(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", string(document), http.StatusCreated)
	restore()
	var written struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	if err := json.Unmarshal(created, &written); err != nil || written.Artifact.ID == "" {
		t.Fatalf("decode the Verification document %s: %v", created, err)
	}
	return issue.Key, written.Artifact.ID
}

// pass stores a tester's pass of check block of issue's Verification document at commit.
func (rig *spendRig) pass(t *testing.T, issue, document, block, commit string) {
	t.Helper()
	if tag, err := rig.database.Pool.Exec(t.Context(), `
		insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
			check_sha256, role, commit_sha, verdict, failed, actor)
		select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'pass', 0,
			'{"kind":"user","id":"alice"}'::jsonb
		from document_blocks where artifact_id = $3::uuid and block_id = $4`,
		issue, commit, document, block); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("store %s's pass at %s: %d rows, %v", block, commit, tag.RowsAffected(), err)
	}
}

// stackBranch is the branch of pull request number of issue's stack (stack).
func stackBranch(issue string, number int) string {
	return fmt.Sprintf("legion/%s-%d", strings.ToLower(issue), number)
}

// stack stores n open pull requests of issue in repo, numbered 1 to n, each on its own branch
// (stackBranch) into main, and answers the window's snapshot and evaluation of a pass that finds
// all n ready and admits them in number order.
func (rig *spendRig) stack(t *testing.T, repo, issue string, n int) (mergewindow.Snapshot, mergewindow.Evaluation) {
	t.Helper()
	snapshot := mergewindow.Snapshot{Repo: repo, DefaultBranch: "main", BaseSHA: strings.Repeat("c", 40)}
	var admissions []mergewindow.Admission
	for number := 1; number <= n; number++ {
		head := fmt.Sprintf("%040d", 1000*n+number)
		branch := stackBranch(issue, number)
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
			values ($1, $2, $3, $4, 'main', 'open', $5, now(), now())`, repo, number, head, branch, issue); err != nil {
			t.Fatalf("store the head of %s#%d: %v", repo, number, err)
		}
		snapshot.PullRequests = append(snapshot.PullRequests, mergewindow.PullRequest{Number: number, Head: head, FactsHead: head, ChecksHead: head,
			HeadRef: branch, BaseRef: "main",
			Approvals:        []mergewindow.Approval{{Reviewer: "alice", Commit: head, Proof: mergewindow.Readiness{Ready: true}}},
			SuccessfulChecks: []string{mergebot.CIOKCheck, "pr-title", "private-names"}, Mergeable: mergewindow.MergeableYes,
			Rank: mergewindow.DeliveryRank{Known: true, HasIssue: true, IssueKey: issue}})
		admissions = append(admissions, mergewindow.Admission{Number: number, Head: head, Kind: mergewindow.Free})
	}
	var passAt time.Time
	if err := rig.database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&passAt); err != nil {
		t.Fatal(err)
	}
	fingerprint := "spend-" + repo
	if _, err := rig.database.Pool.Exec(t.Context(), `insert into merge_window_passes(repo,completed) values($1,$2)`, repo, fingerprint); err != nil {
		t.Fatalf("record the window pass of %s: %v", repo, err)
	}
	return snapshot, mergewindow.Evaluation{Judgement: storetest.Judgement(t, rig.database.Pool, passAt), PassAt: passAt,
		InputFingerprint: fingerprint, Admissions: admissions}
}

// step runs one Step of a print-mode merge bot built as main builds it, after the window handed it
// the evaluation e of s, and answers the calls charged to the installation while it ran.
func (rig *spendRig) step(t *testing.T, bot *mergebot.Bot, s mergewindow.Snapshot, e mergewindow.Evaluation) (charged, listings int64) {
	t.Helper()
	charged, listings = rig.charged.Load(), rig.listings.Load()
	bot.OnEvaluation(t.Context(), s.Repo, s, e)
	bot.OnPass(t.Context(), s.Repo)
	bot.Step(t.Context())
	return rig.charged.Load() - charged, rig.listings.Load() - listings
}

func (rig *spendRig) bot(repo string) *mergebot.Bot {
	boot := rig.boot
	boot.MergeBotModes = mergebot.Modes{repo: mergebot.ModePrint}
	boot.MergeBotGroupSizes = mergebot.GroupSizes{repo: 8}
	return newMergeBot(boot, rig.database.Pool, rig.app.GitHub(), rig.app.APIDeps(), nil)
}

// spendCIOnly is a Verification document with one check CI proves, the kind of check whose read
// listed the check runs of every open head of the issue.
func spendCIOnly(string) string {
	return ":::check{#c1 negative_control=\"A head whose CI fails.\" ci_check=\"ci-ok\"}\nThe whole of CI passes at the head.\n:::\n"
}

// A step of the merge bot calls GitHub no more for a larger stack. Each step reads the results of
// each ready pull request's issue; for a stack of n ready pull requests of one issue whose check CI
// proves, that read listed the check runs of all n open heads for each of the n pull requests,
// n² listings a step, in each process, at each judged pass and each minute's recheck. The read now
// answers from the window's snapshot, so a step for a stack of 1, 3 or 6 lists nothing and makes no
// call charged to the installation.
func TestAMergeBotStepCallsGitHubNoMoreForALargerStack(t *testing.T) {
	t.Parallel()
	rig := newSpendRig(t)
	var got []string
	failed := false
	for _, n := range []int{1, 3, 6} {
		repo := fmt.Sprintf("acme/stack-%d", n)
		issue, _ := rig.issue(t, repo, spendCIOnly)
		s, e := rig.stack(t, repo, issue, n)
		charged, listings := rig.step(t, rig.bot(repo), s, e)
		got = append(got, fmt.Sprintf("n=%d: %d calls, %d listings", n, charged, listings))
		failed = failed || charged != 0
	}
	t.Logf("calls charged to the installation by one step: %s", strings.Join(got, "; "))
	if failed {
		t.Fatalf("a step's calls grow with the stack (%s); want none for any n", strings.Join(got, "; "))
	}
}

// spendBranchRead is a Verification document whose second check names the branch of the stack's
// first pull request, so each results read at a head also makes the read that names no commit,
// which still calls GitHub where a result's commit is one no stored head names.
func spendBranchRead(key string) string {
	return spendCIOnly(key) + "\n:::check{#c2 surface=\"cli\" run=\"go test ./...\" branches=\"" + stackBranch(key, 1) +
		"\"}\nThe part passes at its own head.\n:::\n"
}

// spendUnheaded is a commit no stored head names, at which c2 of spendBranchRead passes, so the
// read that names no commit asks GitHub for its pull requests.
var spendUnheaded = fmt.Sprintf("%040d", 99)

// The merge bot stops at its budget of GitHub calls, and nothing else does. With one call of the
// bot's budget left on the installation, a step spends that call, sends none past it, records no
// group and keeps the judgement; an agent's read through the GitHub proxy under the same
// installation still reaches GitHub. Once the budget refills, the next step asks GitHub again for
// the commit whose ask the budget held, which left no failed mark, and records the kept judgement.
// The control, the same step with budget left, reads the issue's repository, asks GitHub for that
// commit, and records its judgement.
func TestASpentMergeBotBudgetHoldsTheBotsStepAndNoOtherCaller(t *testing.T) {
	t.Parallel()
	rig := newSpendRig(t)
	records := mergebotstore.New(rig.database.Pool)
	judged := func(repo string) int64 {
		t.Helper()
		latest, err := records.LatestJudgement(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		return latest
	}
	stack := func(repo string) (mergewindow.Snapshot, mergewindow.Evaluation) {
		t.Helper()
		issue, document := rig.issue(t, repo, spendBranchRead)
		rig.pass(t, issue, document, "c2", spendUnheaded)
		return rig.stack(t, repo, issue, 6)
	}

	const control = "acme/spent-control"
	cs, ce := stack(control)
	sent := rig.sentCount()
	asked := rig.pullsAsked.Load()
	t.Logf("before the control step GitHub was asked, with the installation's token: %v", rig.sentSince(0))
	charged, _ := rig.step(t, rig.bot(control), cs, ce)
	t.Logf("the control step asked GitHub, with the installation's token: %v", rig.sentSince(sent))
	if asked = rig.pullsAsked.Load() - asked; charged == 0 || asked == 0 || judged(control) != ce.Judgement {
		t.Fatalf("the control step made %d calls charged to the installation, %d asks for a commit's pull requests, and recorded judgement %d "+
			"(want %d); want calls and asks, so that a spent budget has an ask to hold, and the judgement recorded",
			charged, asked, judged(control), ce.Judgement)
	}

	// One call left, and none refilled for the next hour: the step's read of the issue's repository
	// goes through and its ask for the commit's pull requests, the control's second call, is held.
	spend := func(calls int) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), `
			insert into github_caller_budgets (caller, scope, calls, at) values ($1, 'installation:1', $2, now() + interval '1 hour')
			on conflict (caller, scope) do update set calls = excluded.calls, at = excluded.at`, mergebot.GitHubCaller, calls); err != nil {
			t.Fatalf("set the merge bot's budget to %d calls: %v", calls, err)
		}
	}
	spend(1)
	const repo = "acme/spent"
	s, e := stack(repo)
	bot := rig.bot(repo)
	sent = rig.sentCount()
	charged, _ = rig.step(t, bot, s, e)
	t.Logf("the step with one call left asked GitHub, with the installation's token: %v", rig.sentSince(sent))
	if charged > 1 {
		t.Errorf("the step with one call of the bot's budget left made %d calls charged to the installation; want at most that one", charged)
	}
	if latest := judged(repo); latest == e.Judgement {
		t.Errorf("the step with the bot's budget spent recorded judgement %d; want none recorded, the judgement kept for a later step", latest)
	}
	proxied := rig.proxied.Load()
	rig.call(t, http.MethodGet, "/api/github/rest/repos/acme/widgets/pulls/1", "", http.StatusOK)
	if rig.proxied.Load() == proxied {
		t.Error("an agent's read through the GitHub proxy did not reach GitHub while the merge bot's budget was spent")
	}

	spend(75)
	asked, sent = rig.pullsAsked.Load(), rig.sentCount()
	bot.OnPass(t.Context(), repo)
	bot.Step(t.Context())
	t.Logf("the step after the refill asked GitHub, with the installation's token: %v", rig.sentSince(sent))
	if asked = rig.pullsAsked.Load() - asked; asked == 0 {
		t.Error("once the budget refilled, the next step asked GitHub nothing for the commit whose ask the budget held; want it asked again, with no failed mark left")
	}
	if latest := judged(repo); latest != e.Judgement {
		t.Errorf("once the budget refilled, the next step recorded judgement %d; want the kept judgement %d", latest, e.Judgement)
	}
}

// spendBranchCI is a Verification document whose check CI proves is due at every open head, beside
// a check that names a branch no pull request is on, so each results read at a head also makes the
// read that names no commit, which lists the check runs of every open head of the issue.
func spendBranchCI(key string) string {
	return spendCIOnly(key) + "\n:::check{#c2 surface=\"cli\" run=\"go test ./...\" branches=\"legion/elsewhere\"}\nThe part passes at its own head.\n:::\n"
}

// A step reads the issue's checks that names no commit once for all of a stack's pull requests, so
// for an issue whose checks name a branch it lists each open head once, not once for each pull
// request: about n calls a step for a stack of n, where reading it for each pull request is n².
func TestABranchReadStepListsEachOpenHeadOnce(t *testing.T) {
	t.Parallel()
	rig := newSpendRig(t)
	var got []string
	failed := false
	for _, n := range []int{1, 3, 6} {
		repo := fmt.Sprintf("acme/branch-stack-%d", n)
		issue, _ := rig.issue(t, repo, spendBranchCI)
		s, e := rig.stack(t, repo, issue, n)
		charged, listings := rig.step(t, rig.bot(repo), s, e)
		got = append(got, fmt.Sprintf("n=%d: %d calls, %d listings", n, charged, listings))
		failed = failed || listings > int64(n) || charged > int64(2*n+2)
	}
	t.Logf("calls charged to the installation by one step: %s", strings.Join(got, "; "))
	if failed {
		t.Fatalf("a step's calls grow faster than the stack (%s); want at most one listing of each open head", strings.Join(got, "; "))
	}
}
