//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/reviewround"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

const mergeWaitBase = "main"

const mergeWaitBaseTip = "5a0c3e1f7b9d2468ace013579bdf2468ace13579"

const (
	mergeWaitFirstHead  = "4c1d0b9a7e52f38610d4c2b7a9e5f0318d6b2c47"
	mergeWaitSecondHead = "8b3e5f1c9d04a7268f1b3c5d7e9a0b2c4d6e8f13"
)

const (
	mergeWaitMovingHead = "0d7a4e61b9c3528f0a1b2c3d4e5f60718293a4b5"
	mergeWaitClosedHead = "f3e2d1c0b9a8978685746352413f2e1d0c9b8a79"
)

type mergeWaitReadableLive struct {
	liveProof
	rt                                      *fake.Runtime
	github                                  *mergeWaitGitHub
	stuck, moving, closed                   string
	stuckNumber, movingNumber, closedNumber int
	openedAt, pushedAt                      time.Time
	seq                                     int64
	built                                   *built
	reviewers                               map[string]*mergeWaitReviewer
}

type mergeWaitReviewer struct {
	session, secret string
	generation      uint64
	sh              *shim
}

//nolint:paralleltest // a live proof on the one NATS server LEGION_E2E_NATS_URL names: it creates the stream ENVOY_NOTIFICATIONS there and writes the file LEGION_E2E_DAEMON_LOG names, which a proof beside it would share, and its steps watch liveSettle's 3 s for what must not happen.
func TestTheMergeWaitSaysWhatAReviewRoundWaitsOnFromGitHubLive(t *testing.T) {
	r := newMergeWaitReadableLive(t)
	r.step("merge-wait-appears", r.mergeWaitAppears)
	r.step("a-confirming-read-moves-the-stamp", r.aConfirmingReadMovesTheStamp)
	r.step("a-changing-read", r.aChangingRead)
	r.step("a-push-moves-the-head", r.aPushMovesTheHead)
	r.step("the-negative-control", r.theNegativeControl)
	r.step("the-wait-ends", r.theWaitEnds)
}

func newMergeWaitReadableLive(t *testing.T) *mergeWaitReadableLive {
	t.Helper()
	proof := newLiveProof(t, "scripts/e2e/merge-wait-readable.sh")
	number, err := strconv.ParseInt(randomSuffix(t)[:6], 16, 64)
	if err != nil {
		t.Fatal(err)
	}
	opened := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	r := &mergeWaitReadableLive{
		liveProof: proof, rt: fake.NewRuntime(),
		stuck: proof.cfg.Project + "-1", moving: proof.cfg.Project + "-2", closed: proof.cfg.Project + "-3",
		stuckNumber: int(number) + 1, movingNumber: int(number) + 2, closedNumber: int(number) + 3,
		openedAt: opened, pushedAt: opened.Add(30 * time.Minute),
		built: &built{}, reviewers: map[string]*mergeWaitReviewer{},
	}
	r.github = newMergeWaitGitHub(t)
	r.github.open(r.stuckNumber, claim.IssueBranch(r.stuck), mergeWaitFirstHead, true, "draft", r.openedAt)
	r.github.open(r.movingNumber, claim.IssueBranch(r.moving), mergeWaitMovingHead, true, "blocked", r.openedAt)
	r.seed()
	board := httptest.NewServer(http.HandlerFunc(r.serveDispatch))
	t.Cleanup(board.Close)
	r.cfg.DispatchURL = board.URL
	r.rt.InPod = true
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = r.github.url
	r.d = startDaemonLogging(t, r.cfg, o, r.log())
	return r
}

func (r *mergeWaitReadableLive) serveDispatch(w http.ResponseWriter, req *http.Request) {
	if req.Method != http.MethodGet || req.URL.Path != "/api/v2/repositories/"+liveRepo+"/forward-merge" {
		r.board.ServeHTTP(w, req)
		return
	}
	query := req.URL.Query()
	if query.Get("base") != mergeWaitBase || query.Get("from") != mergeWaitFirstHead || query.Get("to") != mergeWaitSecondHead {
		r.t.Errorf("forward-merge read has unexpected query %s", req.URL.RawQuery)
		http.Error(w, "wrong commit pair", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(dispatch.ForwardMergeAnswer{
		Read: true, Base: mergeWaitBaseTip, From: mergeWaitFirstHead, To: mergeWaitSecondHead,
		BaseMergesOnly: new(false), ConflictMerges: []string{},
	}); err != nil {
		r.t.Errorf("write forward-merge answer: %v", err)
	}
}

func (r *mergeWaitReadableLive) seed() {
	t := r.t
	t.Helper()
	ctx := context.Background()
	for _, key := range []string{r.stuck, r.moving, r.closed} {
		r.board.show(key, "in_progress")
	}
	r.write("the three issues, their pull requests and their slots", func(tx pgx.Tx) error {
		for i, seeded := range []struct {
			key    string
			number int
			head   string
			state  record.PullRequestState
		}{
			{r.stuck, r.stuckNumber, mergeWaitFirstHead, record.PullRequestOpen},
			{r.moving, r.movingNumber, mergeWaitMovingHead, record.PullRequestOpen},
			{r.closed, r.closedNumber, mergeWaitClosedHead, record.PullRequestClosed},
		} {
			if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
				Key: seeded.key, Repo: liveRepo, DefaultBranch: mergeWaitBase, GitHubRepo: liveRepo, Tree: seeded.key,
				Project: r.cfg.Project, Title: "the issue whose approval waits on GitHub", Phase: phase.Reviewing,
				Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: fmt.Sprintf("U%d", i),
				LastDispatchSeq: 1, HandedOver: true,
			}, phase.Reviewing); err != nil {
				return err
			}
			if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
				State: seeded.state, Issue: seeded.key, Repo: liveRepo, Number: seeded.number,
				Branch: claim.IssueBranch(seeded.key), HeadSHA: seeded.head, Base: mergeWaitBase,
				HeadUpdatedAt: r.openedAt, Failing: []string{},
			}); err != nil {
				return err
			}
			task := fmt.Sprintf("Review pull request #%d at %s.", seeded.number, seeded.head) + reviewround.RoundSentence("")
			run, err := recordtest.SeedEntry(ctx, tx, r.records, seeded.key, claim.RoleReviewer,
				record.RunEntry{Entry: 1, Task: task, Given: task,
					GivenPull: record.PullRequestSnapshot{Known: true, Repo: liveRepo, Number: seeded.number}}, time.Time{})
			if err != nil {
				return err
			}
			reviewer := record.PhaseRow{Issue: seeded.key, Role: claim.RoleReviewer, Claim: run.Claim,
				StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position()}
			if seeded.state == record.PullRequestClosed {
				reviewer.Decision = &record.ReviewDecision{State: "approved", Head: seeded.head}
				reviewer.ReviewedHead = seeded.head
			}
			if err := r.records.PutPhase(ctx, tx, reviewer); err != nil {
				return err
			}
		}
		return r.admit(ctx, tx, r.stuck, r.moving, r.closed)
	})
	for _, key := range []string{r.stuck, r.moving, r.closed} {
		if _, err := r.st.OpenTreeLifecycle(ctx, r.project, key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open the lifecycle of %s: %v", key, err)
		}
		for _, role := range claim.Roles {
			writePrompt(t, r.cfg, r.token(key, role))
		}
		if key == r.closed {
			continue
		}
		r.admitReleased(r.token(key, claim.RoleReviewer), key, claim.RoleReviewer, "ses-reviewer-"+strings.ToLower(key))
	}
	r.note("seeded: %s in reviewing on open pull request #%d at %s, %s in reviewing on open #%d at %s, and %s in reviewing with #%d recorded closed at %s, its reviewer's approval standing there; each reviewer run holds entry 1 and its task; the reviewer's claim of %s and of %s released with distinct sessions kept; base %s, GitHub's clock %s",
		r.stuck, r.stuckNumber, mergeWaitShort(mergeWaitFirstHead), r.moving, r.movingNumber, mergeWaitShort(mergeWaitMovingHead),
		r.closed, r.closedNumber, mergeWaitShort(mergeWaitClosedHead), r.stuck, r.moving,
		mergeWaitBase, r.openedAt.Format(time.RFC3339))
}

func (r *mergeWaitReadableLive) write(what string, body func(tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return body(tx)
	}); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
}

func (r *mergeWaitReadableLive) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatal(err)
	}
	return token
}

func (r *mergeWaitReadableLive) aChangingRead() {
	t := r.t
	before := r.mergeWaitOf(r.stuck)
	r.github.answers(r.stuckNumber, true, "unknown")
	r.publishBasePush()
	r.note("drove a push onto %s while GitHub is recomputing the merge state", mergeWaitBase)

	wait := r.waitForWait(r.stuck, "the merge wait of "+r.stuck+" reading unknown",
		func(got *api.MergeWaitView) bool { return got != nil && got.MergeState == "unknown" })
	if wait.StateReadAt == nil || !wait.StateReadAt.After(*before.StateReadAt) {
		t.Fatalf("the changing read left %s stamped %v, want a moment after %v", r.stuck, wait.StateReadAt, before.StateReadAt)
	}
	if wait.WaitsOn != mergeWaitFirstHead {
		t.Fatalf("%s waits on %s after the changing read, want the same head %s: only GitHub's answer about it changed", r.stuck, wait.WaitsOn, mergeWaitFirstHead)
	}
	if wait.ToldState != "draft" || wait.ToldHead != mergeWaitFirstHead {
		t.Fatalf("%s was told stuck at %s/%s after the changing read, want the earlier draft finding at %s kept",
			r.stuck, wait.ToldHead, wait.ToldState, mergeWaitFirstHead)
	}
	r.note("read back: mergeState moved %q → %q and stateReadAt %s → %s, on the same head %s, with the previous notice mark unchanged (toldState %q)",
		before.MergeState, wait.MergeState, before.StateReadAt.Format(time.RFC3339Nano), wait.StateReadAt.Format(time.RFC3339Nano),
		mergeWaitShort(wait.WaitsOn), wait.ToldState)
}

func (r *mergeWaitReadableLive) theNegativeControl() {
	t := r.t
	r.submitReview(r.moving, record.ReviewRequestChanges, mergeWaitMovingHead)
	r.note("drove the reviewer's REQUEST_CHANGES of %s at %s, which ends its round", r.moving, mergeWaitShort(mergeWaitMovingHead))
	rejected := r.waitForIssue(r.moving, "the issue "+r.moving+" back in implementing",
		func(got api.Issue) bool { return got.Phase == phase.Implementing })
	r.note("read back: %s is in %s — its round ended, so nothing of it waits on GitHub, whatever GitHub answers for its head (%q)",
		r.moving, rejected.Phase, rejected.PullRequest.MergeState)

	issues := r.issuesJSON()
	if !keyCarried(t, issues[r.stuck], "mergeWait") {
		t.Fatalf("%s carries no mergeWait key in the body the control is read from, want the wait of step 4", r.stuck)
	}
	for _, key := range []string{r.moving, r.closed} {
		if keyCarried(t, issues[key], "mergeWait") {
			t.Fatalf("%s carries a mergeWait key, want the key left off the object altogether: %s", key, issues[key]["mergeWait"])
		}
	}
	r.note("read back from one body: %s carries `mergeWait`, %s does not — its round ended — and %s does not either, though its reviewer's approval stands at the head its pull request was closed at, because the object is for an open pull request alone (classify.RoundWaitsOnMergeState holds only for an open pull request)",
		r.stuck, r.moving, r.closed)
}

func (r *mergeWaitReadableLive) theWaitEnds() {
	t := r.t
	before := r.mergeWaitOf(r.stuck)
	r.github.answers(r.stuckNumber, true, "behind")
	r.publishBasePush()
	r.note("drove one more push onto %s, GitHub now answering %s %q, a state record.MergeState.Mergeable holds true of",
		mergeWaitBase, mergeWaitShort(before.WaitsOn), "behind")

	advanced := r.waitForIssue(r.stuck, "the issue "+r.stuck+" out of reviewing",
		func(got api.Issue) bool { return got.Phase != phase.Reviewing })
	if advanced.Phase != phase.Accepting {
		t.Fatalf("%s is in %s after the read, want accepting: the approval that stood ends the round (TriggerReviewApproved)", r.stuck, advanced.Phase)
	}
	if advanced.MergeWait != nil {
		t.Fatalf("%s carries a merge wait on %s after the round ended, want none", r.stuck, advanced.MergeWait.WaitsOn)
	}
	if carried := r.issuesJSON()[r.stuck]; keyCarried(t, carried, "mergeWait") {
		t.Fatalf("%s's view carries a mergeWait key after the round ended, want the key left off the object", r.stuck)
	}
	r.note("read back: %s is in %s, its pull request #%d reads mergeState %q, and its view carries no mergeWait key — the round that waited on GitHub is over",
		r.stuck, advanced.Phase, advanced.PullRequest.Number, advanced.PullRequest.MergeState)
}

func (r *mergeWaitReadableLive) stuckNotices(key string) []string {
	t := r.t
	t.Helper()
	architect, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	var reasons []string
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(architect)) {
		var payload struct {
			Kind   string `json:"kind"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal([]byte(published.Payload), &payload); err != nil {
			continue
		}
		if payload.Kind == "review-stuck" {
			reasons = append(reasons, payload.Reason)
		}
	}
	return reasons
}

func (r *mergeWaitReadableLive) mergeWaitOf(key string) *api.MergeWaitView {
	r.t.Helper()
	issue := r.issue(key)
	if issue.MergeWait == nil {
		r.t.Fatalf("%s carries no mergeWait, want the wait its round is in", key)
	}
	return issue.MergeWait
}

func (r *mergeWaitReadableLive) waitForWait(key, what string, want func(*api.MergeWaitView) bool) *api.MergeWaitView {
	r.t.Helper()
	var last *api.MergeWaitView
	testwait.Eventually(r.t, what, func() bool {
		last = r.issue(key).MergeWait
		return want(last)
	})
	return last
}

func (r *mergeWaitReadableLive) waitForIssue(key, what string, want func(api.Issue) bool) api.Issue {
	r.t.Helper()
	var last api.Issue
	testwait.Eventually(r.t, what, func() bool {
		last = r.issue(key)
		return want(last)
	})
	return last
}

func (r *mergeWaitReadableLive) issuesJSON() map[string]map[string]json.RawMessage {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET /legion/v1/state = %d %s, want 200", status, body)
	}
	var state struct {
		Issues map[string]map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state body: %v", err)
	}
	return state.Issues
}

func keyCarried(t *testing.T, issue map[string]json.RawMessage, key string) bool {
	t.Helper()
	if issue == nil {
		t.Fatalf("the state body holds no object for the issue whose %s key was read", key)
	}
	_, carried := issue[key]
	return carried
}

func (r *mergeWaitReadableLive) submitReview(key string, event record.ReviewEvent, head string) {
	r.t.Helper()
	submitted := r.d.submitReview(api.ReviewSubmitRequest{GrantID: r.reviewerGrant(key), Event: event,
		Body: "The reviewer's " + string(event) + " of " + head + "."})
	if submitted.Head != head {
		r.t.Fatalf("the daemon posted %s's reviewer's %s at %s, want %s", key, event, submitted.Head, head)
	}
}

func (r *mergeWaitReadableLive) reviewerGrant(key string) string {
	t := r.t
	t.Helper()
	token := r.token(key, claim.RoleReviewer)
	resumed := false
	testwait.Eventually(t, "the launch of "+string(token), func() bool {
		if r.launchedClaim(token) {
			return true
		}
		if !resumed && slices.ContainsFunc(r.d.claims(), func(c api.OperatorClaim) bool { return c.Token == token && c.State == "suspended" }) {
			status, body := r.d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/resume", nil, true)
			switch {
			case status/100 == 2:
				resumed = true
			case status == http.StatusConflict && strings.Contains(string(body), "not suspended"):
				resumed = true
			default:
				t.Fatalf("the operator's resume of %s = %d %s", token, status, body)
			}
		}
		return false
	})
	launch := lastLaunch(t, r.rt, token)
	held := r.reviewers[key]
	if held == nil || held.generation != launch.Generation {
		held = r.registerReviewer(token, "ses-reviewer-"+strings.ToLower(key), launch)
		r.reviewers[key] = held
	}
	status, body := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: held.session, Secret: held.secret, Tree: key, Issue: key}, false)
	if status != http.StatusOK {
		t.Fatalf("the grant of %s = %d %s, want 200", token, status, body)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(body, &granted); err != nil {
		t.Fatalf("decode the grant of %s: %v", token, err)
	}
	return granted.GrantID
}

func (r *mergeWaitReadableLive) launchedClaim(token claim.Token) bool {
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token {
			return true
		}
	}
	return false
}

func (r *mergeWaitReadableLive) registerReviewer(token claim.Token, session string, launch runtime.SpawnSpec) *mergeWaitReviewer {
	t := r.t
	t.Helper()
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	r.notices.holds(string(token), session)
	sh := dialShim(t, address, launch.BootToken)
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	r.note("registered %s's launch of generation %d as session %s, ready", token, launch.Generation, session)
	return &mergeWaitReviewer{session: session, secret: registered.Secret, generation: launch.Generation, sh: sh}
}

func mergeWaitLine(wait *api.MergeWaitView) string {
	read, updated := "never", "none"
	if wait.StateReadAt != nil {
		read = wait.StateReadAt.Format(time.RFC3339Nano)
	}
	if wait.HeadUpdatedAt != nil {
		updated = wait.HeadUpdatedAt.Format(time.RFC3339)
	}
	return fmt.Sprintf("waitsOn %s, mergeState %q, stateReadAt %s, headUpdatedAt %s, checkRuns %d, toldHead %s, toldState %q",
		mergeWaitShort(wait.WaitsOn), wait.MergeState, read, updated, wait.CheckRuns, mergeWaitShort(wait.ToldHead), wait.ToldState)
}

func mergeWaitShort(sha string) string {
	if len(sha) <= 7 {
		return sha
	}
	return sha[:7]
}

type mergeWaitGitHub struct {
	t       *testing.T
	url     string
	mu      sync.Mutex
	pulls   map[int]*mergeWaitPull
	reviews githubReviews
}

type mergeWaitPull struct {
	branch    string
	sha       string
	mergeable bool
	state     string
	updatedAt time.Time
	withheld  bool
	refused   int
	answered  int
}

func newMergeWaitGitHub(t *testing.T) *mergeWaitGitHub {
	t.Helper()
	g := &mergeWaitGitHub{t: t, pulls: map[int]*mergeWaitPull{}}
	g.url = githubtest.Server(t, githubtest.Spec{Handle: g.ServeHTTP})
	return g
}

func (g *mergeWaitGitHub) open(number int, branch, sha string, mergeable bool, state string, updated time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[number] = &mergeWaitPull{branch: branch, sha: sha, mergeable: mergeable, state: state, updatedAt: updated}
}

func (g *mergeWaitGitHub) head(number int, sha string, updated time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pull(number).sha, g.pull(number).updatedAt = sha, updated
}

func (g *mergeWaitGitHub) answers(number int, mergeable bool, state string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pull(number).mergeable, g.pull(number).state = mergeable, state
}

func (g *mergeWaitGitHub) withhold(number int, yes bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pull(number).withheld = yes
}

func (g *mergeWaitGitHub) refusals(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pull(number).refused
}

func (g *mergeWaitGitHub) answeredReads(number int) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.pull(number).answered
}

func (g *mergeWaitGitHub) pull(number int) *mergeWaitPull {
	g.t.Helper()
	pull, served := g.pulls[number]
	if !served {
		g.t.Fatalf("the GitHub stand-in serves no pull request #%d", number)
	}
	return pull
}

func (g *mergeWaitGitHub) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if g.reviews.serve(w, req) {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if req.Method == http.MethodPost && req.URL.Path == "/graphql" {
		if asked, batch := liveBatchQuery(req); batch {
			g.answerBatch(w, asked)
			return
		}
		_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		return
	}
	if (req.Method == http.MethodGet && g.answer(w, req.URL.Path)) || answerRoleFileRead(w, req) {
		return
	}

	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"message":"Not Found"}`)
}

func (g *mergeWaitGitHub) answerBatch(w http.ResponseWriter, asked []int) {
	withheld := false
	for _, number := range asked {
		if pull, served := g.pulls[number]; served && pull.withheld {
			pull.refused++
			withheld = true
		}
	}
	if withheld {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = io.WriteString(w, `{"message":"Server Error"}`)
		return
	}
	nodes := map[int]map[string]any{}
	for _, number := range asked {
		if pull, served := g.pulls[number]; served {
			pull.answered++
			nodes[number] = liveBatchNode(number, pull.sha, pull.branch, mergeWaitBase, pull.mergeable, pull.state)
		}
	}
	_, _ = io.WriteString(w, liveBatchAnswer(g.t, asked, nodes))
}

func (g *mergeWaitGitHub) answer(w http.ResponseWriter, path string) bool {
	rest, ours := strings.CutPrefix(path, "/repos/"+liveRepo)
	if !ours {
		other, isRepository := strings.CutPrefix(path, "/repos/")
		if parts := strings.Split(other, "/"); isRepository && len(parts) == 2 {
			g.write(w, map[string]any{"full_name": other, "default_branch": mergeWaitBase})
			return true
		}
		return false
	}
	switch rest {
	case "":
		g.write(w, map[string]any{"full_name": liveRepo, "default_branch": mergeWaitBase})
		return true
	case "/pulls":
		g.write(w, []any{})
		return true
	}
	for number, pull := range g.pulls {
		switch rest {
		case fmt.Sprintf("/pulls/%d", number):
			if pull.withheld {
				pull.refused++
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, `{"message":"Server Error"}`)
				return true
			}
			pull.answered++
			g.write(w, map[string]any{
				"number": number, "state": "open", "mergeable": pull.mergeable, "mergeable_state": pull.state,
				"updated_at": pull.updatedAt.UTC().Format(time.RFC3339),
				"base":       map[string]string{"ref": mergeWaitBase, "sha": mergeWaitBaseTip},
				"head":       map[string]string{"ref": pull.branch, "sha": pull.sha},
			})
			return true
		}
	}
	return false
}

func (g *mergeWaitGitHub) write(w http.ResponseWriter, value any) {
	if err := json.NewEncoder(w).Encode(value); err != nil {
		g.t.Errorf("write the GitHub stand-in's answer: %v", err)
	}
}
