//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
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
func TestApprovedReviewUsesDispatchCheckStatesLive(t *testing.T) {
	r := newMergeWaitReadableLive(t)
	r.step("approval-waits-for-dispatch", r.approvalWaitsForDispatch)
	r.step("review-wait-is-absent-from-the-wire", r.checkReviewProjection)
	r.step("the-old-heads-pass-cannot-end-the-round", r.aPushMovesTheHead)
	r.step("dispatch-ends-the-round", r.theWaitEnds)
	r.step("unchanged-answer-sends-no-second-notice", r.replaySettlements)
	r.step("rejected-and-closed-controls", r.theNegativeControl)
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
				Project: r.cfg.Project, Title: "the issue whose approval waits on Dispatch", Phase: phase.Reviewing,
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

func (r *mergeWaitReadableLive) approvalWaitsForDispatch() {
	r.submitReview(r.stuck, record.ReviewApprove, mergeWaitFirstHead)
	r.publishCheckState(mergeWaitFirstHead, "no", "no_result", "not_completed")
	r.approvedAndReviewing(mergeWaitFirstHead)
	if got := r.settledNotices(mergeWaitFirstHead); got != 0 {
		r.t.Fatalf("the pending head sent %d settled notices, want none", got)
	}
	r.note("the review API recorded the approval of %s and the issue is still reviewing with a pending Dispatch check", mergeWaitShort(mergeWaitFirstHead))
}

func (r *mergeWaitReadableLive) checkReviewProjection() {
	r.t.Helper()
	const statePath = "/legion/v1/state"
	status, body := r.d.request(http.MethodGet, statePath, nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET %s = %d %s, want 200", statePath, status, body)
	}
	var state struct {
		Issues map[string]json.RawMessage `json:"issues"`
	}
	if err := json.Unmarshal(body, &state); err != nil {
		r.t.Fatalf("decode GET %s: %v", statePath, err)
	}
	if err := reviewWaitOmitted(state.Issues[r.stuck], r.stuck); err != nil {
		r.t.Fatalf("GET %s: %v", statePath, err)
	}

	recordPath := "/legion/v1/issues/" + r.stuck + "/record"
	status, body = r.d.request(http.MethodGet, recordPath, nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("GET %s = %d %s, want 200", recordPath, status, body)
	}
	if err := reviewWaitOmitted(body, r.stuck); err != nil {
		r.t.Fatalf("GET %s: %v", recordPath, err)
	}
	r.note("state and issue record both include the reviewed issue and its tasks with no mergeWait key")
}

func reviewWaitOmitted(body json.RawMessage, key string) error {
	var view struct {
		Key       string          `json:"key"`
		MergeWait json.RawMessage `json:"mergeWait"`
		Tasks     []struct {
			ID        string          `json:"id"`
			MergeWait json.RawMessage `json:"mergeWait"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(body, &view); err != nil {
		return fmt.Errorf("decode issue %s: %w", key, err)
	}
	if view.Key != key || len(view.Tasks) == 0 {
		return fmt.Errorf("got issue %q with %d tasks, want %s and at least one task", view.Key, len(view.Tasks), key)
	}
	if view.MergeWait != nil {
		return fmt.Errorf("issue %s carries mergeWait: %s, want the key omitted", key, view.MergeWait)
	}
	for _, task := range view.Tasks {
		if task.ID == "" {
			return fmt.Errorf("issue %s has a task with no id", key)
		}
		if task.MergeWait != nil {
			return fmt.Errorf("task %s on %s carries mergeWait: %s, want the key omitted", task.ID, key, task.MergeWait)
		}
	}
	return nil
}

func (r *mergeWaitReadableLive) aPushMovesTheHead() {
	r.github.head(r.stuckNumber, mergeWaitSecondHead, r.pushedAt)
	r.publishPush(r.stuck, mergeWaitFirstHead, mergeWaitSecondHead)
	r.publishSynchronize(r.stuckNumber, r.stuck, mergeWaitSecondHead, r.pushedAt)
	r.waitForIssue(r.stuck, "the pull request at its new head", func(got api.Issue) bool {
		return got.PullRequest != nil && got.PullRequest.Head == mergeWaitSecondHead
	})
	testwait.Eventually(r.t, "the daemon to record the author commit that invalidates the old approval", func() bool {
		read := recordedPull(r.t, r.st.Pool(), r.stuck).ForwardRead
		return read != nil && read.Head == mergeWaitSecondHead && read.Answer != nil && read.Answer.Read && !read.Clean
	})
	r.submitReview(r.stuck, record.ReviewApprove, mergeWaitSecondHead)
	r.publishCheckState(mergeWaitFirstHead, "yes", "", "success")
	r.approvedAndReviewing(mergeWaitSecondHead)
	r.note("the approval of %s still waits after Dispatch's pass of the former head %s", mergeWaitShort(mergeWaitSecondHead), mergeWaitShort(mergeWaitFirstHead))
}

func (r *mergeWaitReadableLive) theWaitEnds() {
	pr := recordedPull(r.t, r.st.Pool(), r.stuck)
	if pr == nil || len(pr.CheckRuns) != 0 {
		r.t.Fatalf("pull request before Dispatch's pass = %+v, want no GitHub check runs", pr)
	}
	r.publishCheckState(mergeWaitSecondHead, "yes", "", "success")
	advanced := r.issue(r.stuck)
	if advanced.Phase != phase.Accepting || advanced.MergeWait != nil {
		r.t.Fatalf("after the current Dispatch pass, phase = %s and merge wait = %+v, want accepting with no GitHub wait", advanced.Phase, advanced.MergeWait)
	}
	r.note("Dispatch's pass of %s moved %s to accepting before any GitHub check settlement", mergeWaitShort(mergeWaitSecondHead), r.stuck)
}

func (r *mergeWaitReadableLive) replaySettlements() {
	testwait.Eventually(r.t, "the first CI settlement notice for the current head", func() bool {
		return r.settledNotices(mergeWaitSecondHead) > 0
	})
	r.publishCheckState(mergeWaitSecondHead, "yes", "", "success")
	r.publishChecks(r.stuckNumber, mergeWaitSecondHead, "unit")
	r.publishChecks(r.stuckNumber, mergeWaitSecondHead, "unit", "lint")
	if testwait.Holds(liveSettle, testwait.Poll, func() bool { return r.settledNotices(mergeWaitSecondHead) > 1 }) {
		r.t.Fatalf("the architect got %d settled notices for an unchanged Dispatch answer, want one", r.settledNotices(mergeWaitSecondHead))
	}
	r.note("the architect got one CI settlement notice for %s after equal Dispatch evidence and two GitHub settlements", mergeWaitShort(mergeWaitSecondHead))
}

func (r *mergeWaitReadableLive) theNegativeControl() {
	r.submitReview(r.moving, record.ReviewRequestChanges, mergeWaitMovingHead)
	rejected := r.waitForIssue(r.moving, "the rejected issue back in implementing", func(got api.Issue) bool {
		return got.Phase == phase.Implementing
	})
	closed := r.issue(r.closed)
	if rejected.MergeWait != nil || closed.MergeWait != nil || closed.Phase != phase.Reviewing {
		r.t.Fatalf("rejected = %+v, closed = %+v, want the rejection to return and the closed pull request to leave review standing", rejected, closed)
	}
	r.note("changes requested sent the second issue back to implementation, and the closed pull request's review stayed open")
}

func (r *mergeWaitReadableLive) approvedAndReviewing(head string) {
	r.t.Helper()
	got := r.issue(r.stuck)
	if got.Phase != phase.Reviewing || got.PullRequest == nil || got.PullRequest.Head != head ||
		got.PullRequest.ReviewDecision != "approved" || got.MergeWait != nil {
		r.t.Fatalf("review at %s = %+v, want a standing approval in reviewing with no GitHub merge wait", head, got)
	}
}

func (r *mergeWaitReadableLive) publishCheckState(head, state, reason, ciCase string) {
	r.t.Helper()
	r.seq++
	seq := 1000 + r.seq
	contractsDir := filepath.Join(proofCheckoutRoot(r.t), "packages", "contracts")
	var event map[string]any
	if err := json.Unmarshal(passedAtFrom(r.t, contractsDir, r.stuck, seq, head, "k1", "k1"), &event); err != nil {
		r.t.Fatalf("decode the check-state fixture: %v", err)
	}
	payload := event["payload"].(map[string]any)
	payload["repo"], payload["pull_requests"], payload["serial"] = liveRepo, []int{r.stuckNumber}, seq
	payload["state"], payload["reason"], payload["ci_case"] = state, reason, ciCase
	r.publishDispatch("notifications.dispatch.issue."+r.stuck+".check.state_changed", event)
	testwait.Eventually(r.t, "the daemon to apply the check-state event", func() bool {
		var applied bool
		err := r.st.Pool().QueryRow(r.t.Context(), `select exists
			(select 1 from check_states where issue = $1 and repo = $2 and head = $3 and check_id = 'k1' and dispatch_seq = $4)`,
			r.stuck, strings.ToLower(liveRepo), head, seq).Scan(&applied)
		if err != nil {
			r.t.Fatalf("check whether the state event applied: %v", err)
		}
		return applied
	})
}

func (r *mergeWaitReadableLive) settledNotices(head string) int {
	role := r.token(r.stuck, claim.RoleArchitect)
	count := 0
	for _, published := range r.notices.acceptedOn(notify.RoleTopicPrefix + string(role)) {
		if strings.Contains(published.Payload, "CI settled") && strings.Contains(published.Payload, head) {
			count++
		}
	}
	return count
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

func (r *mergeWaitReadableLive) publishChecks(number int, head string, names ...string) {
	r.t.Helper()
	r.seq++
	r.publishSettlementOf(number, head, r.seq, names, nil)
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

func (r *mergeWaitReadableLive) publishPush(issue, from, to string) {
	r.t.Helper()
	r.seq++
	r.publishPushOf(issue, from, to)
}

func (r *mergeWaitReadableLive) publishSynchronize(number int, issue, head string, updated time.Time) {
	r.t.Helper()
	r.seq++
	r.publishSynchronizeOf(number, issue, head, mergeWaitBase, "the issue whose approval waits on Dispatch", updated)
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
	nodes := map[int]map[string]any{}
	for _, number := range asked {
		if pull, served := g.pulls[number]; served {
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
