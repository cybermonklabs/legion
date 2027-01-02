//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	reviewWaitPeriod        = 30 * time.Minute
	reviewWaitOtherRevision = "0fade0fade0fade0fade0fade0fade0fade0fade"
)

type reviewWaitPull struct {
	Repository      string                  `json:"repository"`
	Number          int                     `json:"number"`
	Head            string                  `json:"head"`
	GitHubReadiness *report.GitHubReadiness `json:"github_readiness"`
}

type reviewWaitView struct {
	workflow   composedOutsideWorkflow
	snapshot   dispatch.WorkflowSnapshot
	pull       reviewWaitPull
	review     composedReviewAttempt
	merger     composedOutsideSlot
	acceptance composedOutsideSlot
}

type reviewWaitRound struct {
	t                  *testing.T
	f                  *composedOutside
	began              time.Time
	issue              scratchIssue
	listener           *statesListener
	pull               composedPull
	prompts            <-chan composedOwnerAcceptance
	work, reviewer     composedWorker
	implementation     report.Receipt
	authored           report.Receipt
	sent               *parentWaitSends
	clock              *hourClock
	otherRevision      atomic.Bool
	otherRevisionReads atomic.Int32
}

func newReviewWaitRound(t *testing.T, name string, steer bool) *reviewWaitRound {
	if os.Getenv(liveNATSURLEnv) == "" && !slices.Contains(strings.Split(os.Getenv("LEGION_E2E_COMPOSED_CASES"), ","), "review-pass-ci-ok") {
		t.Skip("select the composed review case or run scripts/e2e/composed-workflows.sh")
	}
	r := &reviewWaitRound{t: t, began: time.Now(), sent: &parentWaitSends{}, clock: &hourClock{}}
	window := &rankWindow{t: t, server: t.TempDir()}
	windowRemote := filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(windowRemote), 0o755); err != nil {
		t.Fatal(err)
	}
	reviews := new(githubReviews)
	r.f = newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if req.Method == http.MethodPost && req.URL.Path == "/graphql" && r.otherRevision.Load() {
			return r.answerAtOtherRevision(w, req, name)
		}
		if !strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") || !strings.HasSuffix(req.URL.Path, "/reviews") {
			return false
		}
		return reviews.serve(w, req)
	}, true, "DISPATCH_APP_ID=1", "DISPATCH_MERGE_WINDOW_REPOS="+composedSourceRepo, "DISPATCH_MERGE_WINDOW_WORKER_URL="+window.startWorker())
	f := r.f
	r.mark("the fixture")
	if err := os.Symlink(f.gitHome.Dir(), windowRemote); err != nil {
		t.Fatal(err)
	}
	r.issue = f.issue(f.home, "Review readiness wait", "backlog", "")
	r.listener = f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(r.issue.Key), composedSourceRepo)
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/send" {
			var message listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&message); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			r.sent.add(message)
			_, _ = io.WriteString(w, `{}`)
			return
		}
		f.notices.ServeHTTP(w, req)
	}))
	t.Cleanup(envoy.Close)
	f.home.cfg.EnvoyURL = envoy.URL
	tune := f.home.tune
	f.home.tune = func(o *overrides) {
		tune(o)
		o.outboxNow, o.outboxSweep = r.clock.Now, 100*time.Millisecond
	}
	f.home.boot()
	f.admitWithApprovedSpec(f.home, r.issue)
	r.mark("the admission")
	r.prompts = f.watchOwnerPrompts(r.issue.Key)
	r.pull = f.openDeliveryPull(r.listener, r.issue.Key, claim.IssueBranch(r.issue.Key), "main")
	f.reviewPassRequireMergeWindow(r.pull)
	build := composedOutsideTask("a")
	build["repository"], build["pull_request"], build["merges"] = composedSourceRepo, r.pull.number, true
	technical := composedTaskAs("review", "reviewer")
	technical["attests"] = []string{"a"}
	owner := composedTaskAs(composedReviewOwner, "acceptance")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	tasks, ids := []map[string]any{build, technical, owner}, []string{"a", "review", composedReviewOwner}
	if steer {
		own := composedTaskAs("steer", "acceptance")
		own["agent"] = "owner"
		tasks, ids = append(tasks, own), append(ids, "steer")
	}
	team := f.planTeam(f.home, r.issue.Key)
	plan := f.publishPlan("review-wait-plan-document", team, r.issue.Key, composedPlanMarkdown(ids...))
	f.selectAs("review-wait-selected-plan", team, r.issue.Key, uuid.NewString(), composedPlanBody("owner", plan, 1, tasks...), http.StatusOK)
	r.mark("the plan selected")
	r.work = f.worker(f.home, r.issue.Key, claim.RoleImplementer)
	f.assertStart(r.work, r.issue.Key, f.workflow("review-wait-implementation", r.issue.Key).slot(t, "a"))
	r.implementation = f.report(r.work, report.Facts{Summary: "Work proposed for review", Commit: r.pull.head, Body: `{}`, PullRequest: r.pull.result()})
	r.reviewer = f.worker(f.home, r.issue.Key, claim.RoleReviewer)
	f.assertStart(r.reviewer, r.issue.Key, f.workflow("review-wait-review", r.issue.Key).slot(t, "review"))
	f.reviewPassGitHubReview(r.listener, r.pull, "submitted", composedPersonReview(r.pull.head, "approved", 812))
	f.reviewPassChecks(r.listener, r.pull, []composedReviewCheck{{name: "ci-ok", state: "queued", id: 831}})
	r.authored = f.report(r.reviewer, report.Facts{Summary: "The widget passes review", Commit: r.pull.head, Verdict: "pass", Body: `{"finding":"Widget covered"}`})
	r.mark("the reviewer's pass at H")
	r.stillBlocked("after the pass")
	return r
}

func (r *reviewWaitRound) mark(what string) {
	r.t.Logf("%s at +%.1fs", what, time.Since(r.began).Seconds())
}

func (r *reviewWaitRound) answerAtOtherRevision(w http.ResponseWriter, req *http.Request, name string) bool {
	t := r.t
	recorded := httptest.NewRecorder()
	composedReviewGitHub(t, recorded, req, name, r.f.gitHome, r.f.pullObservations)
	var answer any
	if err := json.Unmarshal(recorded.Body.Bytes(), &answer); err != nil {
		t.Errorf("decode the stand-in's GraphQL answer: %v", err)
		return false
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if reviewWaitOtherRollup(answer, r.pull.head, []any{map[string]any{"__typename": "CheckRun", "name": "ci-ok", "databaseId": 931,
		"status": "COMPLETED", "conclusion": "SUCCESS", "startedAt": now, "completedAt": now,
		"checkSuite": map[string]any{"app": map[string]any{"databaseId": 15368}}}}) {
		r.otherRevisionReads.Add(1)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(recorded.Code)
	_ = json.NewEncoder(w).Encode(answer)
	return true
}

func (r *reviewWaitRound) read(label string) reviewWaitView {
	t := r.t
	t.Helper()
	answer := r.f.call(label, http.MethodGet, "/api/v2/issues/"+r.issue.Key+"/workflow", nil, http.StatusOK)
	var view reviewWaitView
	var pulls struct {
		PullRequests []reviewWaitPull `json:"pull_requests"`
	}
	if err := errors.Join(json.Unmarshal(answer, &view.workflow), json.Unmarshal(answer, &view.snapshot),
		json.Unmarshal(answer, &pulls)); err != nil {
		t.Fatalf("decode %s's workflow: %v", r.issue.Key, err)
	}
	for _, p := range pulls.PullRequests {
		if p.Repository == composedSourceRepo && p.Number == r.pull.number {
			view.pull = p
		}
	}
	view.review = composedReviewAttemptAt(t, view.workflow, r.reviewer.start.Attempt)
	for _, slot := range view.workflow.Tasks {
		switch {
		case strings.HasPrefix(slot.ID, "generated/merger/"):
			view.merger = slot
		case slot.ID == composedReviewOwner:
			view.acceptance = slot
		}
	}
	return view
}

func (r *reviewWaitRound) stillBlocked(when string) {
	t := r.t
	t.Helper()
	view := r.read("review-wait-" + strings.ReplaceAll(when, " ", "-"))
	got := view.review
	if got.Report == nil || got.Report.ID != r.authored.ID || got.Report.Commit != r.pull.head || got.Report.Verdict != "pass" || got.PassStands ||
		len(got.CheckRead) != 1 || got.CheckRead[0].Number != r.pull.number || got.CheckRead[0].Head != r.pull.head ||
		got.CheckRead[0].Reason != "checks_pending" || !slices.Equal(got.CheckRead[0].Checks, []string{"ci-ok"}) {
		t.Fatalf("%s Dispatch holds the review %+v, want the authored pass %s at %s on pull %d, not standing while ci-ok is pending",
			when, got, r.authored.ID, r.pull.head, r.pull.number)
	}
	if view.pull.GitHubReadiness == nil || view.pull.GitHubReadiness.Head != r.pull.head || view.pull.GitHubReadiness.State == report.GitHubReadinessYes {
		t.Fatalf("%s Dispatch reports the readiness of pull %d as %+v, want it read at %s and not ready while ci-ok runs",
			when, r.pull.number, view.pull.GitHubReadiness, r.pull.head)
	}
	if view.acceptance.Ready || view.acceptance.Attempt != "" || view.merger.Ready || view.merger.Attempt != "" {
		t.Fatalf("%s the round of the pass at %s ended while ci-ok runs: acceptance %+v, merger %+v", when, r.pull.head, view.acceptance, view.merger)
	}
}

// TestComposedReviewReadinessWaitLive holds one review round in real Dispatch, with the daemon on
// the controlled runtime and the GitHub stand-in: the reviewer's pass at H stands blocked while
// ci-ok is queued. The issue architect, busy with its own task, declares a wait with a deadline T
// 30 minutes ahead, and the daemon's outbox runs on a test clock. A minute before T nothing is
// sent; a minute after T one message goes to the architect's own session and Dispatch ends the
// wait at its deadline; at 4T there is still that one message. Through all of it there is no new
// session, the controller hears nothing, and the review stays blocked. Then, on the same issue,
// pull, head H and authored pass, the architect ends its own task, GitHub answers the pull's
// readiness with the checks of another commit and the round stays open; GitHub answers at H and
// the round ends: the owner accepts at H and the protected merge of H runs once.
//
//nolint:paralleltest // The composed fixture sets its broker and database environment.
func TestComposedReviewReadinessWaitLive(t *testing.T) {
	r := newReviewWaitRound(t, "review-pass-ci-ok-wait", true)
	f, issue := r.f, r.issue.Key
	architect := f.home.architects[issue]
	local := openOutboxStore(t, f.home.pool)
	var steering store.SavedTaskLaunch
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the architect to run its own task of "+issue, func() bool {
		slot := f.workflow("review-wait-steer", issue).slot(t, "steer")
		if slot.Attempt == "" {
			return false
		}
		launch, found, err := local.LatestTaskLaunch(t.Context(), issue, slot.Key, slot.Attempt)
		if err != nil {
			t.Fatal(err)
		}
		steering = launch
		return found && launch.Session != "" && launch.EndedAt == nil
	})
	if steering.Claim != architect.launch.Claim || steering.Session != architect.session {
		t.Fatalf("the architect's own task runs on claim %s in session %s, want the issue architect's claim %s and session %s",
			steering.Claim, steering.Session, architect.launch.Claim, architect.session)
	}

	launches := len(launchesOf(f.home.rt, architect.launch.Claim))
	declared := r.clock.Now().UTC().Truncate(time.Second)
	wakeAt := declared.Add(reviewWaitPeriod)
	status, body := f.home.d.request(http.MethodPost, "/legion/v1/claims/wait", api.WaitRequest{
		ClaimToken: architect.launch.Claim, SessionID: architect.session, Secret: architect.secret,
		WaitingOn: fmt.Sprintf("review readiness of %s#%d at %s", composedSourceRepo, r.pull.number, r.pull.head), WakeAt: wakeAt.Format(time.RFC3339),
	}, false)
	var declaredWait api.WaitResponse
	if err := json.Unmarshal(body, &declaredWait); status != http.StatusOK || err != nil || declaredWait.Wait == nil ||
		declaredWait.Wait.TaskAttempt != steering.Attempt || declaredWait.Wait.TaskLaunch != steering.Launch || !declaredWait.Wait.WakeAt.Equal(wakeAt) {
		t.Fatalf("the architect declares its wait = %d %s (%v), want 200 naming its attempt %s launch %d at %s",
			status, body, err, steering.Attempt, steering.Launch, wakeAt)
	}
	waitID := declaredWait.Wait.ID
	taskWait := func(label string) report.TaskWait {
		t.Helper()
		var found []report.TaskWait
		for _, w := range r.read(label).snapshot.TaskWaits() {
			if w.ID == waitID {
				found = append(found, w)
			}
		}
		if len(found) != 1 || found[0].Task != steering.Task || found[0].Attempt != steering.Attempt || found[0].Launch != steering.Launch ||
			found[0].Session != architect.session || !found[0].WakeAt.Equal(wakeAt) {
			t.Fatalf("Dispatch records the wait %s as %+v, want one wait of the architect's attempt %s launch %d in session %s due %s",
				waitID, found, steering.Attempt, steering.Launch, architect.session, wakeAt)
		}
		return found[0]
	}
	if w := taskWait("review-wait-declared"); !w.Current || w.EndedAt != nil {
		t.Fatalf("Dispatch records the declared wait as %+v, want it current", w)
	}
	r.mark("the wait declared")

	controller := claim.ControllerToken(f.home.cfg.Project)
	var controllerSession string
	if err := f.home.pool.QueryRow(t.Context(), `select coalesce((select session from claims where token = $1), '')`,
		string(controller)).Scan(&controllerSession); err != nil {
		t.Fatal(err)
	}
	reading := func(when string, delivered int) {
		t.Helper()
		topic := notify.RoleTopicPrefix + string(controller)
		var relayed []string
		for _, s := range r.sent.naming("") {
			target := s.request.TargetSession
			if target == string(controller) || target == topic || controllerSession != "" && target == controllerSession ||
				strings.Contains(s.request.Message, waitID) && target != architect.session {
				relayed = append(relayed, target+": "+s.request.Message)
			}
		}
		for _, published := range f.notices.acceptedOn(topic) {
			if strings.Contains(published.Message, waitID) || strings.Contains(published.Payload, waitID) || strings.Contains(published.Message, issue) {
				relayed = append(relayed, published.Topic+": "+published.Message)
			}
		}
		var notices int
		if err := f.home.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = $1 and (issue = $2 or payload::text like '%' || $3 || '%')`,
			string(record.OutboxKindControllerNotice), issue, waitID).Scan(&notices); err != nil {
			t.Fatal(err)
		}
		if len(relayed) != 0 || notices != 0 {
			t.Fatalf("%s the controller (claim %s, session %q) was told %q and holds %d controller notices for %s, want nothing: the wait is the architect's",
				when, controller, controllerSession, relayed, notices, issue)
		}
		if got := len(r.sent.naming(waitID)); got != delivered {
			t.Fatalf("%s the daemon sent %d messages naming the wait %s, want %d", when, got, waitID, delivered)
		}
		var session string
		var generation uint64
		if err := f.home.pool.QueryRow(t.Context(), `select coalesce(session, ''), generation from claims where token = $1`,
			string(architect.launch.Claim)).Scan(&session, &generation); err != nil {
			t.Fatal(err)
		}
		if got := len(launchesOf(f.home.rt, architect.launch.Claim)); got != launches || session != architect.session || generation != architect.launch.Generation {
			t.Fatalf("%s the architect's claim has session %s at generation %d after %d launches, want session %s at generation %d after %d: no new session",
				when, session, generation, got, architect.session, architect.launch.Generation, launches)
		}
		var rows int
		var due *time.Time
		if err := f.home.pool.QueryRow(t.Context(), `select count(*), max(next_at) from outbox where kind = 'wait_due' and payload->>'id' = $1`,
			waitID).Scan(&rows, &due); err != nil {
			t.Fatal(err)
		}
		if rows > 1 || due != nil && due.After(wakeAt) {
			t.Fatalf("%s the wait %s has %d deadline rows, the last due %v, want none after T %s: no reminder", when, waitID, rows, due, wakeAt)
		}
		r.stillBlocked(when)
	}

	r.clock.passBeyond(wakeAt.Add(-time.Minute - time.Second))
	time.Sleep(time.Second)
	reading("a minute before T", 0)
	if w := taskWait("review-wait-before-t"); !w.Current || w.EndedAt != nil {
		t.Fatalf("a minute before T Dispatch records the wait as %+v, want it current", w)
	}
	r.mark("the reading a minute before T")

	r.clock.passBeyond(wakeAt.Add(time.Minute - time.Second))
	testwait.Holds(10*time.Second, testwait.Poll, func() bool { return len(r.sent.naming(waitID)) > 0 })
	if told := r.sent.naming(waitID); len(told) != 1 || told[0].request.TargetSession != architect.session {
		var targets []string
		for _, s := range told {
			targets = append(targets, s.request.TargetSession)
		}
		t.Fatalf("a minute after T the deadline of the architect's wait %s went to %q, want one message to the architect's own session %s",
			waitID, targets, architect.session)
	}
	if told := r.sent.naming(waitID)[0].request; told.Handoff == nil || *told.Handoff || told.SourceSession != dispatch.DaemonSession(f.home.cfg.Project) {
		t.Fatalf("the deadline message %+v, want a live-only message from the daemon's session", told)
	}
	testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "Dispatch to end the wait "+waitID, func() bool {
		w := taskWait("review-wait-ended")
		return !w.Current && w.EndedAt != nil
	})
	if w := taskWait("review-wait-after-t"); w.EndReason != report.WaitEndDeadline {
		t.Fatalf("Dispatch ended the wait as %+v, want its deadline", w)
	}
	reading("a minute after T", 1)
	r.mark("the reading a minute after T")

	r.clock.passBeyond(declared.Add(4*reviewWaitPeriod - time.Second))
	time.Sleep(time.Second)
	reading("at 4T", 1)
	r.mark("the reading at 4T")

	r.ownerReport("the architect's own task", "review-wait-steer-report", steering.Attempt, steering.Launch, steering.BindingID,
		report.Facts{Summary: "The review readiness wait is handled", Verdict: "pass"})
	r.refusesOtherRevision()
	r.mergesAtH()
}

// TestComposedReviewReadinessMergeLive holds the same review round until GitHub's readiness of the
// pull comes at H. The reviewer's pass at H is blocked while ci-ok is queued. Then ci-ok ends at H,
// and GitHub answers the pull's readiness with the checks of another commit: the round does not
// end, and neither acceptance nor the merger may start. Then GitHub answers with the checks of H:
// Dispatch reports the pull ready at H, the same pass stands, the owner starts acceptance at H,
// the merger starts at H with the review as its input, lands H, and Dispatch closes the issue.
//
//nolint:paralleltest // The composed fixture sets its broker and database environment.
func TestComposedReviewReadinessMergeLive(t *testing.T) {
	r := newReviewWaitRound(t, "review-pass-ci-ok-merge", false)
	r.refusesOtherRevision()
	r.mergesAtH()
}

func (r *reviewWaitRound) refusesOtherRevision() {
	t, f, pull := r.t, r.f, r.pull
	t.Helper()
	r.otherRevision.Store(true)
	f.reviewPassChecks(r.listener, pull, []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}})
	f.reviewPassGitHubReview(r.listener, pull, "submitted", composedPersonReview(pull.head, "approved", 814))
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "GitHub to answer the pull's readiness with the checks of another commit",
		func() bool { return r.otherRevisionReads.Load() > 0 })
	var premature string
	if testwait.Holds(4*time.Second, testwait.Poll, func() bool {
		view := r.read("review-wait-other-revision")
		switch {
		case view.pull.GitHubReadiness != nil && view.pull.GitHubReadiness.State == report.GitHubReadinessYes:
			premature = fmt.Sprintf("Dispatch reports pull %d ready as %+v", pull.number, view.pull.GitHubReadiness)
		case view.acceptance.Ready || view.acceptance.Attempt != "":
			premature = fmt.Sprintf("acceptance may start: %+v", view.acceptance)
		case view.merger.Ready || view.merger.Attempt != "":
			premature = fmt.Sprintf("the merger may start: %+v", view.merger)
		}
		return premature != ""
	}) {
		t.Fatalf("the pass at %s ended the round on readiness with the checks of %s: %s", pull.head, reviewWaitOtherRevision, premature)
	}
	r.mark("readiness with the checks of another commit")
}

func (r *reviewWaitRound) mergesAtH() {
	t, f, issue, pull := r.t, r.f, r.issue.Key, r.pull
	t.Helper()
	r.otherRevision.Store(false)
	f.reviewPassGitHubReview(r.listener, pull, "submitted", composedPersonReview(pull.head, "approved", 815))
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to confirm the readiness of the pull at H", func() bool {
		view := r.read("review-wait-readiness-at-h")
		return view.pull.GitHubReadiness != nil && view.pull.GitHubReadiness.Head == pull.head &&
			view.pull.GitHubReadiness.State == report.GitHubReadinessYes
	})
	if got := r.read("review-wait-standing").review; !got.PassStands || got.Report == nil || got.Report.ID != r.authored.ID || got.Report.Commit != pull.head {
		t.Fatalf("after readiness at %s Dispatch holds the review %+v, want the authored pass %s standing", pull.head, got, r.authored.ID)
	}
	frame := f.observeOwnerAcceptance("review-wait-owner-start", pull, r.authored, r.prompts)
	r.mark("the owner's start after readiness at H")
	launch := frame.TaskLaunch
	binding, err := composedReportBinding(frame.Message, composedWorkerStart{Attempt: launch.Attempt, Launch: launch.Launch})
	if err != nil {
		t.Fatal(err)
	}
	r.ownerReport("the owner's acceptance", "review-wait-owner-acceptance", launch.Attempt, launch.Launch, binding,
		report.Facts{Summary: "Accept the reviewed change", Commit: pull.head, Verdict: "pass"})
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})

	merger := f.worker(f.home, issue, claim.RoleMerger)
	view := r.read("review-wait-merger")
	f.assertStart(merger, issue, view.merger)
	if got := composedReviewAttemptAt(t, view.workflow, merger.start.Attempt); !got.launchedAt(merger.start, pull.head) ||
		!slices.ContainsFunc(got.Inputs, func(input composedReviewInput) bool { return input.Attempt == r.reviewer.start.Attempt }) {
		t.Fatalf("the protected merge started as %+v, want it at %s with the review %s as its input", got, pull.head, r.reviewer.start.Attempt)
	}
	r.mark("the merger's start")
	landed := f.landDeliveryPull(r.listener, "review-wait-merge", pull, true)
	merged := f.report(merger, report.Facts{Summary: "The change is merged", Commit: pull.head,
		PullRequest: &report.ResultPullRequest{Repository: composedSourceRepo, Number: pull.number, MergeCommit: landed.Merge}})
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to close "+issue+" after its protected merge", func() bool {
		return f.readClose("review-wait-closed", issue).State == "closed"
	})
	var mergers []string
	for _, raw := range r.read("review-wait-merged-once").workflow.Attempts {
		var attempt struct {
			ID       string            `json:"id"`
			Task     string            `json:"task"`
			Launches []json.RawMessage `json:"launches"`
		}
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatalf("decode an attempt of %s: %v", issue, err)
		}
		if strings.HasPrefix(attempt.Task, "generated/merger/") {
			mergers = append(mergers, fmt.Sprintf("attempt %s launched %d times", attempt.ID, len(attempt.Launches)))
		}
	}
	if want := fmt.Sprintf("attempt %s launched 1 times", merger.start.Attempt); len(mergers) != 1 || mergers[0] != want {
		t.Fatalf("the protected merge of pull %d at %s ran as %q, want it once: %s", pull.number, pull.head, mergers, want)
	}
	r.mark("the close")
	f.finish([]composedWorkerStart{r.work.start, r.reviewer.start, merger.start}, []report.Receipt{r.implementation, r.authored, merged})
}

func (r *reviewWaitRound) ownerReport(what, label, attempt string, launch uint64, binding string, facts report.Facts) report.Receipt {
	t, f, issue := r.t, r.f, r.issue.Key
	t.Helper()
	client, session := f.architectClient(composedTeam{rig: f.home, issue: issue})
	submission := report.Submission{Launch: launch, BindingID: binding, Facts: facts}
	key, err := dispatch.ForwardReportKey(issue, attempt, submission)
	if err != nil {
		t.Fatal(err)
	}
	answer := f.callKeyedWith(client, label, http.MethodPut, "/api/v2/issues/"+issue+"/runs/"+attempt+"/reports", key, submission, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(answer, &receipt); err != nil || !receipt.ForLaunch(issue, attempt, launch, session) {
		t.Fatalf("%s was answered %s (%v)", what, answer, err)
	}
	return receipt
}

func reviewWaitOtherRollup(value any, head string, checks []any) bool {
	changed := false
	switch v := value.(type) {
	case map[string]any:
		if rollup, ok := v["readinessHead"].(map[string]any); ok {
			if commit, ok := rollup["commit"].(map[string]any); ok && commit["oid"] == head {
				commit["oid"] = reviewWaitOtherRevision
				rollup["contexts"] = map[string]any{"totalCount": len(checks), "pageInfo": map[string]any{"hasNextPage": false}, "nodes": checks}
				changed = true
			}
		}
		for _, child := range v {
			changed = reviewWaitOtherRollup(child, head, checks) || changed
		}
	case []any:
		for _, child := range v {
			changed = reviewWaitOtherRollup(child, head, checks) || changed
		}
	}
	return changed
}
