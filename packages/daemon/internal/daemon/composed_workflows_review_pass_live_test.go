//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const composedReviewOwner = "accept"

type composedFailedReview struct {
	fixture            *composedOutside
	listener           *statesListener
	pull               composedPull
	work, review, next composedWorker
	implementation     report.Receipt
	failure            report.Receipt
	appApproval        githubReviewAnswer
	ownerPrompts       <-chan composedOwnerAcceptance
}

type composedReviewInput struct {
	Attempt string `json:"attempt"`
	Attests bool   `json:"attests"`
}

type composedReviewLaunch struct {
	Number    uint64            `json:"number"`
	Session   string            `json:"session"`
	Placement *report.Placement `json:"placement"`
}

type composedReviewCheckRead struct {
	Repository string   `json:"repository"`
	Number     int      `json:"number"`
	Head       string   `json:"head"`
	Reason     string   `json:"reason"`
	Checks     []string `json:"checks"`
}

type composedReviewAttempt struct {
	ID         string                    `json:"id"`
	Current    bool                      `json:"current"`
	PassStands bool                      `json:"pass_stands"`
	Decision   string                    `json:"decision"`
	Report     *report.Receipt           `json:"report"`
	Findings   []string                  `json:"findings"`
	Inputs     []composedReviewInput     `json:"inputs"`
	PassedFor  []string                  `json:"independent_for"`
	Launches   []composedReviewLaunch    `json:"launches"`
	CheckRead  []composedReviewCheckRead `json:"review_checks"`
}

func composedReviewAttemptAt(t *testing.T, view composedOutsideWorkflow, id string) composedReviewAttempt {
	t.Helper()
	for _, raw := range view.Attempts {
		var attempt composedReviewAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			t.Fatal(err)
		}
		if attempt.ID == id {
			return attempt
		}
	}
	t.Fatalf("Dispatch did not enumerate the observed attempt %s on %s", id, view.Issue)
	return composedReviewAttempt{}
}

func (a composedReviewAttempt) launchedAt(start composedWorkerStart, head string) bool {
	return slices.ContainsFunc(a.Launches, func(launch composedReviewLaunch) bool {
		return launch.Number == start.Launch && launch.Session == start.Session &&
			launch.Placement != nil && launch.Placement.Repository == composedSourceRepo && launch.Placement.Revision == head
	})
}

func composedReviewPassFirst(t *testing.T) {
	r := composedReviewFailure(t, "review-pass-first")
	r.fixture.finish([]composedWorkerStart{r.work.start, r.review.start, r.next.start}, []report.Receipt{r.implementation, r.failure})
}

func composedReviewPassMergeOnly(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-merge-only", false, false)
}

func composedReviewPassCIOK(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok", true, false)
}

func composedReviewPassCIOKAfterMerge(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok-after-merge", true, true)
}

func composedReviewPassSecond(t *testing.T, name string, ciOK, mergeBeforeCompletion bool) {
	t.Helper()
	r := composedReviewFailure(t, name)
	f, listener, original := r.fixture, r.listener, r.pull
	pull := original
	pull.head = f.gitHome.Commit(t, pull.branch, map[string]string{"widget.txt": "the corrected widget case\n"}, "Correct the returned implementation")
	if pull.head == original.head {
		t.Fatal("the second implementation did not create a different commit")
	}
	pull.object = maps.Clone(original.object)
	head, ok := original.object["head"].(map[string]any)
	if !ok {
		t.Fatalf("the original pull did not have a head: %+v", original.object)
	}
	revised := maps.Clone(head)
	revised["sha"] = pull.head
	pull.object["head"], pull.object["mergeable"], pull.object["mergeable_state"] = revised, true, "blocked"
	pull.object["updated_at"] = time.Now().UTC().Format(time.RFC3339Nano)
	pull.object["requested_reviewers"], pull.object["requested_teams"] = []any{}, []any{}
	f.deliveryObservation(listener, "synchronize", pull, pull.object)
	testwait.Eventually(t, "Dispatch to record the corrected pull head", func() bool {
		return slices.ContainsFunc(f.workflow("corrected-pull-head", pull.issue).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		})
	})
	second := f.report(r.next, report.Facts{Summary: "Fix the reviewed widget case", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	reviewer := f.nextWorkerDelivery(r.review)
	f.assertStart(reviewer, pull.issue, f.workflow("second-review", pull.issue).slot(t, "review"))
	ready := composedReviewAttemptAt(t, f.workflow("second-review-input", pull.issue), reviewer.start.Attempt)
	if reviewer.start.Attempt == r.review.start.Attempt || !ready.launchedAt(reviewer.start, pull.head) ||
		!slices.Contains(ready.Inputs, composedReviewInput{Attempt: second.Run, Attests: true}) {
		t.Fatalf("the second live reviewer did not read the returned input: %+v", ready)
	}
	requireAssessment := func(label string, receipt *report.Receipt, standing bool, reason string, checks ...string) {
		t.Helper()
		view := f.workflow(label, pull.issue)
		got := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
		if receipt == nil {
			if got.Report != nil || got.PassStands {
				t.Fatalf("%s settled the review without a report: %+v", label, got)
			}
			return
		}
		if got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != pull.head ||
			got.Report.Verdict != "pass" || got.PassStands != standing {
			t.Errorf("%s: actual Dispatch report decision %q, stands=%t, receipt=%+v; want original authored pass, stands=%t",
				label, got.Decision, got.PassStands, got.Report, standing)
		}
		acceptance := view.slot(t, composedReviewOwner)
		if !standing && (acceptance.Ready || acceptance.Attempt != "") {
			t.Errorf("%s started or released owner acceptance while ci-ok was queued: %+v", label, acceptance)
		}
		if len(got.CheckRead) != 1 {
			t.Errorf("%s: Dispatch returned review checks %+v, want one reading for pull %d at %s", label, got.CheckRead, pull.number, pull.head)
			return
		}
		read := got.CheckRead[0]
		if read.Repository != composedSourceRepo || read.Number != pull.number || read.Head != pull.head ||
			read.Reason != reason || !slices.Equal(read.Checks, checks) {
			t.Errorf("%s: Dispatch read review checks %+v, want pull %d at %s with reason %s and checks %v",
				label, read, pull.number, pull.head, reason, checks)
		}
	}
	reason, pending := "merge_checks_pending", []string{"Dispatch verification", "merge-window"}
	if ciOK {
		reason, pending = "checks_pending", []string{"ci-ok"}
		f.reviewPassChecks(listener, pull, []composedReviewCheck{{name: "ci-ok", state: "queued", id: 831}})
	} else {
		f.reviewPassChecks(listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "in_progress", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
	}
	requireAssessment("before-authored-pass", nil, false, "")
	accepted := f.report(reviewer, report.Facts{Summary: "The widget correction passes review", Commit: pull.head, Verdict: "pass", Body: `{"finding":"Widget case now covered"}`})
	requireAssessment("after-authored-pass-with-checks-pending", &accepted, !ciOK, reason, pending...)
	starts := []composedWorkerStart{r.work.start, r.review.start, r.next.start, reviewer.start}
	requireOwner := func(label string) composedOwnerAcceptance {
		t.Helper()
		return f.observeOwnerAcceptance(label, pull, accepted, r.ownerPrompts)
	}
	if !ciOK && !t.Failed() {
		requireOwner("owner-start-before-merge-checks-conclude")
	}
	f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "changes_requested", 813))
	dismissal := r.appApproval
	dismissal.State = "dismissed"
	f.reviewPassGitHubReview(listener, pull, "dismissed", dismissal)
	requireAssessment("after-external-request-and-dismissal", &accepted, !ciOK, reason, pending...)
	if ciOK {
		if mergeBeforeCompletion {
			f.landDeliveryPull(listener, "merged-while-review-waits", pull, true)
			f.waitForMergedReviewChecks(pull)
			requireAssessment("merged-while-ci-ok-queued", &accepted, false, reason, pending...)
			if state := f.readClose("close-held-while-ci-ok-queued", pull.issue); state.State != "open" || state.Disposition != nil {
				t.Fatalf("the protected merge closed %s while required ci-ok was queued: %+v", pull.issue, state)
			}
		}
		f.reviewPassChecks(listener, pull, []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}})
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the same review after ci-ok", func() bool {
			view := f.workflow("settling-ci-ok", pull.issue)
			attempt := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
			return attempt.PassStands && attempt.Report != nil && attempt.Report.ID == accepted.ID
		})
		reason, pending = "checks_complete", nil
	} else {
		f.reviewPassChecks(listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "completed", conclusion: "success", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
		pending = []string{"Dispatch verification"}
	}
	requireAssessment("after-pending-required-check-concludes", &accepted, true, reason, pending...)
	if !t.Failed() {
		if ciOK {
			frame := requireOwner("owner-start-after-ci-ok-concludes")
			if mergeBeforeCompletion {
				f.reportOwnerAcceptanceAndObserveClose(pull, frame)
			}
		}
		f.finish(starts, []report.Receipt{r.implementation, r.failure, second, accepted})
	}
}
func (f *composedOutside) waitForMergedReviewChecks(pull composedPull) {
	t := f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the pull merge before ci-ok concludes", func() bool {
		var settled bool
		err := db.QueryRow(t.Context(), `
			select exists(select from pull_request_heads
				where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'merged')
				and not exists(select from workflow_review_checks_owed where issue_key = $4)
				and not exists(select from check_states_owed where issue_key = $4 and due_at <= now())
		`, composedSourceRepo, pull.number, pull.head, pull.issue).Scan(&settled)
		if err != nil {
			t.Fatal(err)
		}
		return settled
	})
}

type composedOwnerAcceptance struct {
	shimwire.Prompt
	stream *shim
}

func (f *composedOutside) watchOwnerPrompts(issue string) <-chan composedOwnerAcceptance {
	t := f.t
	t.Helper()
	owner := f.home.architects[issue]
	if owner.session == "" {
		t.Fatalf("the issue's original architect has no registered session: %s", issue)
	}
	built := f.streams[f.home]
	built.mu.Lock()
	address := built.address
	built.mu.Unlock()
	stream := dialShim(t, address, owner.launch.BootToken)
	acceptance := make(chan composedOwnerAcceptance, 1)
	stream.serve(func() {
		for {
			line, err := stream.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			message, err := shimwire.Decode(line)
			if err != nil {
				t.Errorf("decode the architect's frame: %v", err)
				return
			}
			switch frame := message.(type) {
			case shimwire.NegotiateProtocol:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				stream.answerState(frame.ID, stream.inTurn.Load())
			case shimwire.Prompt:
				stream.send(shimwire.Response{ID: frame.ID, Command: shimwire.TypePrompt, Success: true})
				stream.send(shimwire.AgentStart{DeliveryID: frame.DeliveryID})
				if launch := frame.TaskLaunch; launch != nil && strings.Contains(launch.Task, "#"+composedReviewOwner+"@") {
					select {
					case acceptance <- composedOwnerAcceptance{Prompt: frame, stream: stream}:
					case <-t.Context().Done():
						return
					}
				} else {
					stream.send(shimwire.AgentEnd{})
					stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})
				}
			}
		}
	})
	return acceptance
}

func (f *composedOutside) observeOwnerAcceptance(label string, pull composedPull, review report.Receipt, prompts <-chan composedOwnerAcceptance) composedOwnerAcceptance {
	t := f.t
	t.Helper()
	owner := f.home.architects[pull.issue]
	f.workflow(label+"-awaited", pull.issue)
	var frame composedOwnerAcceptance
	testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "the assigned architect to start acceptance on "+pull.issue, func() bool {
		select {
		case frame = <-prompts:
			return true
		default:
			return false
		}
	})
	view := f.workflow(label, pull.issue)
	slot := view.slot(t, composedReviewOwner)
	launch := frame.TaskLaunch
	if launch == nil || launch.Issue != pull.issue || launch.Task != slot.Key || launch.Attempt != slot.Attempt {
		t.Fatalf("the architect received the wrong task launch: got %+v want %+v", launch, slot)
	}
	attempt := composedReviewAttemptAt(t, view, launch.Attempt)
	if !slices.Contains(attempt.Inputs, composedReviewInput{Attempt: review.Run, Attests: true}) ||
		!attempt.launchedAt(composedWorkerStart{Launch: launch.Launch, Session: owner.session}, pull.head) {
		t.Fatalf("owner acceptance did not start under %s at %s with the authored review %s: %+v", owner.session, pull.head, review.ID, attempt)
	}
	status, body := f.home.d.request(http.MethodPost, "/legion/v1/claims/task", claim.TaskDeliveryRequest{
		BootCaller: claim.BootCaller{BootToken: owner.launch.BootToken}, Generation: owner.launch.Generation,
		DeliveryID: frame.DeliveryID, TaskLaunch: *launch,
	}, false)
	var received api.ClaimTaskResponse
	if status != http.StatusOK || json.Unmarshal(body, &received) != nil || received.DeliveryID != frame.DeliveryID {
		t.Fatalf("the assigned architect could not read the active acceptance delivery: HTTP %d %s", status, body)
	}
	composedCapture(t, f.name+"-"+label+"-delivery.json", map[string]any{
		"session": owner.session, "claim": owner.launch.Claim, "launch": launch, "review": review.ID,
		"head": pull.head, "delivery": frame.DeliveryID,
	})
	return frame
}

func (f *composedOutside) reportOwnerAcceptanceAndObserveClose(pull composedPull, frame composedOwnerAcceptance) {
	t := f.t
	t.Helper()
	launch := frame.TaskLaunch
	client, session := f.architectClient(composedTeam{rig: f.home, issue: pull.issue})
	start := composedWorkerStart{Attempt: launch.Attempt, Launch: launch.Launch}
	binding, err := composedReportBinding(frame.Message, start)
	if err != nil {
		t.Fatal(err)
	}
	if state := f.readClose("close-held-before-owner-acceptance", pull.issue); state.State != "open" || state.Disposition != nil {
		t.Fatalf("Dispatch closed %s before the assigned architect reported acceptance: %+v", pull.issue, state)
	}
	reportWrite := report.Submission{
		Launch: launch.Launch, BindingID: binding,
		Facts: report.Facts{Summary: "Accept the reviewed correction", Commit: pull.head, Verdict: "pass"},
	}
	key, err := dispatch.ForwardReportKey(pull.issue, launch.Attempt, reportWrite)
	if err != nil {
		t.Fatal(err)
	}
	body := f.callKeyedWith(client, "owner-acceptance-report", http.MethodPut,
		"/api/v2/issues/"+pull.issue+"/runs/"+launch.Attempt+"/reports", key, reportWrite, http.StatusOK)
	var receipt report.Receipt
	if err := json.Unmarshal(body, &receipt); err != nil || receipt.ID == "" ||
		!receipt.ForLaunch(pull.issue, launch.Attempt, launch.Launch, session) ||
		receipt.Commit != pull.head || receipt.Verdict != "pass" || receipt.Status == report.Historical {
		t.Fatalf("acceptance did not record the bound architect's pass: %s (%v)", body, err)
	}
	frame.stream.send(shimwire.AgentEnd{})
	frame.stream.send(shimwire.PromptResult{ID: frame.ID, AgentInvoked: true, Status: "completed"})

	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to request verified close after acceptance", func() bool {
		closed = f.readClose("automatic-verified-close", pull.issue)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Outcome != "closed" || closed.Request.Issue != pull.issue || closed.Request.Actor != actor {
		t.Fatalf("the daemon did not record verified close for the accepted change: %+v", closed)
	}
	f.verifiedCloseEvent(pull.issue, closed.Request.RequestID, actor)
}

type composedReviewCheck struct {
	name, state, conclusion string
	id                      int
}

func (f *composedOutside) reviewPassChecks(listener *statesListener, pull composedPull, checks []composedReviewCheck) {
	f.t.Helper()
	now := time.Now().UTC()
	repo := map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source",
		"default_branch": "main", "owner": map[string]string{"login": "example-org"}}
	runs := make([]map[string]any, 0, len(checks))
	var deliveries []string
	for _, check := range checks {
		app := map[string]any{"id": 15368, "slug": "github-actions"}
		run := map[string]any{
			"id": check.id, "name": check.name, "head_sha": pull.head, "status": check.state,
			"conclusion": check.conclusion, "started_at": now.Format(time.RFC3339Nano),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", composedSourceRepo, check.id+1000, check.id),
			"app":      app, "pull_requests": []map[string]any{{"number": pull.number}},
			"check_suite": map[string]any{"id": check.id + 100, "head_branch": pull.branch, "head_sha": pull.head, "created_at": now.Format(time.RFC3339Nano)},
			"output":      map[string]any{"title": nil, "summary": nil},
		}
		action := "created"
		if check.state == "completed" {
			action = "completed"
			run["completed_at"] = now.Format(time.RFC3339Nano)
		}
		delivery := fmt.Sprintf("%s-check-%d-%s", f.name, check.id, check.state)
		listener.postAs("check_run", delivery, map[string]any{
			"action": action, "repository": repo, "sender": map[string]string{"login": "github-actions[bot]", "type": "Bot"},
			"check_run": run, "installation": map[string]int{"id": 1},
		})
		runs = append(runs, run)
		deliveries = append(deliveries, delivery)
	}
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/commits/"+pull.head+"/check-runs",
		map[string]any{"total_count": len(runs), "check_runs": runs})
	awaitCIApplied(f.t, f.board.database, deliveries)
	composedCapture(f.t, fmt.Sprintf("%s-checks-%s.json", f.name, checks[0].state), runs)
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	persisted := make([]json.RawMessage, 0, len(checks))
	for _, check := range checks {
		var row json.RawMessage
		err := conn.QueryRow(f.t.Context(), `
			select jsonb_build_object('repository', repo, 'head', head_sha, 'run', check_run_id,
				'name', name, 'status', status, 'conclusion', conclusion, 'delivery', delivery)
			from ci_check_runs where repo = $1 and head_sha = $2 and check_run_id = $3
				and name = $4 and status = $5 and conclusion = $6
		`, composedSourceRepo, pull.head, check.id, check.name, check.state, check.conclusion).Scan(&row)
		if err != nil {
			f.t.Fatalf("Dispatch lacks check %s/%d at pull %d head %s in state %s/%s: %v",
				check.name, check.id, pull.number, pull.head, check.state, check.conclusion, err)
		}
		persisted = append(persisted, row)
	}
	composedCapture(f.t, fmt.Sprintf("%s-check-records-%s.json", f.name, checks[0].state), persisted)
}

func composedReviewFailure(t *testing.T, name string) composedFailedReview {
	t.Helper()
	reviews := new(githubReviews)
	f := newComposedOutsideWithGitHub(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") || !strings.HasSuffix(req.URL.Path, "/reviews") {
			return false
		}
		if req.Method == http.MethodPost && req.Header.Get("Authorization") != "Bearer "+workflowAppToken {
			http.Error(w, "Only the review App may post a review here.", http.StatusForbidden)
			return true
		}
		return reviews.serve(w, req)
	})
	issue := f.issue(f.home, "Review pass witness", "backlog", "")
	listener := f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	var ownerPrompts <-chan composedOwnerAcceptance
	if name != "review-pass-first" {
		ownerPrompts = f.watchOwnerPrompts(issue.Key)
	}
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	f.reviewPassRequireMergeWindow(pull)
	testwait.Eventually(t, "the opened pull to reach the running daemon", func() bool {
		var stored bool
		err := f.home.pool.QueryRow(t.Context(), `select exists (
			select 1 from pull_requests where lower(repo) = $1 and number = $2 and head_sha = $3 and issue = $4
		)`, composedSourceRepo, pull.number, pull.head, issue.Key).Scan(&stored)
		if err != nil {
			t.Fatal(err)
		}
		return stored
	})
	build := composedOutsideTask("a")
	build["repository"], build["pull_request"], build["merges"] = composedSourceRepo, pull.number, true
	technical := composedTaskAs("review", "reviewer")
	technical["attests"] = []string{"a"}
	owner := composedTaskAs(composedReviewOwner, "acceptance")
	owner["agent"], owner["attests"] = "owner", []string{"review"}
	team := f.planTeam(f.home, issue.Key)
	plan := f.publishPlan("review-pass-plan-document", team, issue.Key, composedPlanMarkdown("a", "review", composedReviewOwner))
	f.selectAs("review-pass-selected-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, build, technical, owner), http.StatusOK)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("first-implementation", issue.Key).slot(t, "a"))
	implementation := f.submitWorkerReport(work, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Work proposed for review", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	f.assertStart(reviewer, issue.Key, f.workflow("first-review", issue.Key).slot(t, "review"))

	appApproval := f.reviewPassAppApproval(reviewer, pull)
	f.reviewPassGitHubReview(listener, pull, "submitted", appApproval)
	before := f.workflow("after-app-approval", issue.Key)
	if a := composedReviewAttemptAt(t, before, reviewer.start.Attempt); a.Report != nil || a.PassStands ||
		before.slot(t, composedReviewOwner).Ready || before.slot(t, "a").Attempt != work.start.Attempt {
		t.Fatalf("the review App approval settled an unreported review: %+v", a)
	}
	failed := f.submitWorkerReport(reviewer, composedWorkerReportInput{AwaitNextTask: name != "review-pass-first",
		Facts: report.Facts{Summary: "Fix the missing widget case", Commit: pull.head, Verdict: "fail", FailedTasks: []string{"a"}, Body: `{"finding":"No widget case"}`}})
	f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 812))
	after := f.workflow("after-person-approval", issue.Key)
	outcome := composedReviewAttemptAt(t, after, reviewer.start.Attempt)
	if outcome.Report == nil || outcome.Report.ID != failed.ID || outcome.Report.Verdict != "fail" || outcome.Report.Commit != pull.head ||
		outcome.Decision != "fail" || outcome.PassStands || after.slot(t, composedReviewOwner).Ready || after.slot(t, composedReviewOwner).Attempt != "" {
		t.Fatalf("the person's approval after the authored failure changed its original verdict or started acceptance: %+v", outcome)
	}
	next := f.nextWorkerDelivery(work)
	returned := f.workflow("returned-implementation", issue.Key)
	f.assertStart(next, issue.Key, returned.slot(t, "a"))
	if next.start.Attempt == work.start.Attempt || !slices.Contains(composedReviewAttemptAt(t, returned, next.start.Attempt).Findings, failed.ID) {
		t.Fatalf("the returned implementer did not receive the failed review receipt %s under a new attempt", failed.ID)
	}
	return composedFailedReview{fixture: f, listener: listener, pull: pull, work: work, review: reviewer,
		next: next, implementation: implementation, failure: failed, appApproval: appApproval, ownerPrompts: ownerPrompts}
}

func (f *composedOutside) reviewPassRequireMergeWindow(pull composedPull) {
	f.t.Helper()
	conn, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer conn.Close(f.t.Context())
	tag, err := conn.Exec(f.t.Context(), `update merge_window_repositories set required_checks = array['merge-window'] where repo = $1`, composedSourceRepo)
	if err != nil || tag.RowsAffected() != 1 {
		f.t.Fatalf("configure the isolated pull %d's required merge-window check: %s, %v", pull.number, tag, err)
	}
}

func (f *composedOutside) reviewPassAppApproval(reviewer composedWorker, pull composedPull) githubReviewAnswer {
	f.t.Helper()
	const body = "Reviewed this implementation at its original head."
	if err := reviewer.input.Encode(composedWorkerReportInput{Review: &api.ReviewSubmitRequest{
		Head: pull.head, Event: record.ReviewApprove, Body: body,
		PullRequest: &api.ReviewPullRequest{Repo: composedSourceRepo, Number: pull.number},
	}}); err != nil {
		f.t.Fatal(err)
	}
	submitted := reviewer.read(f.t).Review
	if submitted == nil || submitted.ReviewID == 0 || submitted.Head != pull.head {
		f.t.Fatalf("the registered reviewer did not post the App approval at %s: %+v", pull.head, submitted)
	}
	var held bool
	err := f.home.pool.QueryRow(f.t.Context(), `select exists (
		select 1 from submitted_reviews where issue = $1 and lower(repo) = $2 and number = $3
			and head = $4 and claim = $5 and session = $6 and review_id = $7 and event = 'approve'
	)`, pull.issue, composedSourceRepo, pull.number, pull.head, string(reviewer.start.Claim),
		reviewer.start.Session, submitted.ReviewID).Scan(&held)
	if err != nil || !held {
		f.t.Fatalf("App approval %d was not recorded for the original reviewer claim and session: %v", submitted.ReviewID, err)
	}
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, pull.path()+"/reviews", nil, func(*http.Request) {})
	var reviews []githubReviewAnswer
	if status != http.StatusOK || json.Unmarshal(answer, &reviews) != nil || len(reviews) != 1 {
		f.t.Fatalf("the GitHub stand-in did not return its one posted review: HTTP %d %s", status, answer)
	}
	review := reviews[0]
	if review.ID != submitted.ReviewID || review.CommitID != pull.head || review.User.Login != reviewAppLogin ||
		review.State != "APPROVED" || review.Body != body || review.SubmittedAt.IsZero() {
		f.t.Fatalf("the posted App approval differs from the registered reviewer's submission: %+v", review)
	}
	composedCapture(f.t, f.name+"-app-approval.json", review)
	return review
}

func composedPersonReview(head, state string, id int64) githubReviewAnswer {
	review := githubReviewAnswer{ID: id, CommitID: head, State: state, Body: "Independent repository review.",
		SubmittedAt: time.Now().UTC()}
	review.User.Login = "fixture-writer"
	return review
}

func (f *composedOutside) reviewPassGitHubReview(listener *statesListener, pull composedPull, action string, review githubReviewAnswer) {
	f.t.Helper()
	actor := map[string]any{"login": review.User.Login, "type": "User", "id": 43}
	if review.User.Login == reviewAppLogin {
		actor["type"], actor["id"] = "Bot", 1
	}
	delivery := fmt.Sprintf("%s-review-%s-%d", f.name, action, review.ID)
	envelope := map[string]any{
		"action": action, "pull_request": maps.Clone(pull.object), "sender": actor,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1},
		"review": map[string]any{"id": review.ID, "node_id": fmt.Sprintf("review-%d", review.ID), "state": strings.ToLower(review.State),
			"commit_id": review.CommitID, "submitted_at": review.SubmittedAt.Format(time.RFC3339Nano),
			"user": actor, "author_association": "COLLABORATOR", "body": review.Body},
	}
	listener.postAs("pull_request_review", delivery, envelope, statesHookTarget{kind: "integration", id: 1})
	testwait.WithinPolling(f.t, 20*time.Second, testwait.Poll, "the daemon's exact GitHub review receipt "+delivery, func() bool {
		var applied bool
		if err := f.home.pool.QueryRow(f.t.Context(), `select exists (select 1 from processed_events
			where source='github' and event_id in ($1, 'github.' || $1))`, delivery).Scan(&applied); err != nil {
			f.t.Fatal(err)
		}
		return applied
	})
	composedCapture(f.t, delivery+".json", envelope)
	var observed bool
	if err := f.home.pool.QueryRow(f.t.Context(), `select exists (
		select 1 from pull_requests where lower(repo) = $1 and number = $2
			and (case when $3 then $4 = any(dismissed_review_ids) else review_seen = $4 end)
	)`, composedSourceRepo, pull.number, action == "dismissed", review.ID).Scan(&observed); err != nil || !observed {
		f.t.Fatalf("daemon receipt %s did not store the exact GitHub review %d: %v", delivery, review.ID, err)
	}
}

// awaitCIApplied waits until Dispatch's CI intake has applied each delivery, and fails the test
// where it parked one. Its first home, forward_count_live_test.go, went with the daemon's GitHub
// reads; this proof's CI evidence still goes through Dispatch's own intake.
func awaitCIApplied(t *testing.T, database string, deliveries []string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("connect to Dispatch's database: %v", err)
	}
	defer conn.Close(context.Background())
	type applied struct{ applied, parked int }
	got := testwait.Until(t, "Dispatch's CI intake to apply "+strings.Join(deliveries, ", "), func() (applied, bool) {
		var read applied
		err := conn.QueryRow(t.Context(), `select
			(select count(distinct a.delivery_id) from applied_deliveries a
				where a.delivery_id = any($1) and a.effect like 'ci\_%'
				and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect)),
			(select count(*) from ci_event_parked p where p.delivery = any($1))`, deliveries).Scan(&read.applied, &read.parked)
		return read, err == nil && (read.applied == len(deliveries) || read.parked > 0)
	})
	if got.parked > 0 {
		t.Fatalf("Dispatch's CI intake parked %d of the deliveries %v; see ci_event_parked in its database", got.parked, deliveries)
	}
}

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestAnEarlyDependentWhoseHeadLacksItsInputsAttestationHeadReturnsToItsImplementation(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	f := newComposedOutside(t, "join-attestation-810")
	f.sourceApp(f.home)
	issue := f.issue(f.home, "Check the exact revision of work that started early", "backlog", "")
	dependentBranch := "legion/" + issue.Key + ".dependent"
	branchInstruction := "Continue this work on branch `" + dependentBranch + "`."
	producer := composedOutsideTask("input")
	dependent := composedOutsideTask("dependent", "input")
	check := composedTaskAs("check-input", "reviewer")
	check["attests"] = []string{"input"}
	head := composedTaskAs("attestation-head", "joiner", "input", "check-input")
	headReview := composedTaskAs("review-head", "reviewer")
	headReview["attests"] = []string{"attestation-head"}
	sink := composedOutsideTask("finish", "dependent", "check-input")
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	team := f.planTeam(f.home, issue.Key)
	markdown := composedPlanMarkdown("input", "dependent", "check-input", "attestation-head", "review-head", "finish")
	plan := f.publishPlan("early-input-plan", team, issue.Key, strings.Replace(markdown, "Perform dependent.", branchInstruction, 1))
	f.selectAs("early-input-selection", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, producer, dependent, check, head, headReview, sink), http.StatusOK)

	repository := f.gitHome.Dir()
	git := fixturegit.Isolated(t, t.TempDir())
	input := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(input, issue.Key, f.workflow("initial-producer-launch", issue.Key).slot(t, "input"))
	first := f.gitHome.Commit(t, "input", map[string]string{"input.txt": "first\n"}, "Produce the initial input")
	firstReport := f.submitWorkerReport(input, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Publish the initial input", Commit: first, Body: `{}`}})
	early := f.worker(f.home, issue.Key, claim.RoleImplementer, input.start.Claim)
	before := f.workflow("early-dependent-launch", issue.Key)
	dependentSlot := before.slot(t, "dependent")
	f.assertStart(early, issue.Key, dependentSlot)
	initialInputs := []composedReviewInput{{Attempt: firstReport.Run}}
	keepEarly := func(label string) {
		t.Helper()
		view := f.workflow(label, issue.Key)
		f.assertStart(early, issue.Key, view.slot(t, "dependent"))
		a := composedReviewAttemptAt(t, view, early.start.Attempt)
		if !a.Current || a.Report != nil || !slices.Equal(a.Inputs, initialInputs) || len(a.Launches) != 1 ||
			a.Launches[0].Number != early.start.Launch || a.Launches[0].Session != early.start.Session {
			t.Fatalf("%s changed the original implementer's attempt, launch or input: %+v", label, a)
		}
		if ticks, running, err := startTicks(early.start.PID); err != nil || !running || ticks != early.start.StartTicks {
			t.Fatalf("%s changed process %d: ticks=%d running=%t error=%v", label, early.start.PID, ticks, running, err)
		}
		if slot := view.slot(t, "finish"); slot.Ready || slot.Attempt != "" {
			t.Fatalf("%s released downstream work before the dependent's report: %+v", label, slot)
		}
	}
	keepEarly("initial-dependent-input")
	git.Run(repository, "git", "branch", dependentBranch, first)
	f.gitHome.Commit(t, dependentBranch, map[string]string{"started.txt": "early dependent work\n"}, "Start the dependent before the check")

	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	checkLaunch := f.workflow("initial-check-launch", issue.Key)
	f.assertStart(reviewer, issue.Key, checkLaunch.slot(t, "check-input"))
	if review := composedReviewAttemptAt(t, checkLaunch, reviewer.start.Attempt); !review.launchedAt(reviewer.start, first) ||
		!slices.Equal(review.Inputs, []composedReviewInput{{Attempt: firstReport.Run, Attests: true}}) {
		t.Fatalf("initial checker did not attest the original producer at %s: %+v", first, review)
	}
	failure := f.submitWorkerReport(reviewer, composedWorkerReportInput{Replay: true, AwaitNextTask: true,
		Facts: report.Facts{Summary: "The input fails its check", Commit: first, Verdict: "fail", FailedTasks: []string{"input"}, Body: `{}`}})
	failedNotice := f.readInputNotice(early, composedInputNoticeRequest{
		InputAttempt: firstReport.Run, Receipt: failure.ID, Change: "failed", DependentTask: dependentSlot.ID,
	})
	if failedNotice.Revision != first || failedNotice.ID == "" {
		t.Fatalf("the original implementer observed the wrong failed input: %+v, want %s", failedNotice, first)
	}
	keepEarly("dependent-during-input-repair")
	earlyHead := f.gitHome.Commit(t, dependentBranch, map[string]string{"during-repair.txt": "own work during input repair\n"}, "Continue the original dependent during repair")
	var fixed composedWorker
	defer func() {
		if fixed.start.Attempt == "" {
			f.logComposedInputReturn(input.start, failure)
		}
	}()
	fixed = f.nextWorkerDelivery(input)
	next := f.workflow("return-input-for-correction", issue.Key)
	f.assertStart(fixed, issue.Key, next.slot(t, "input"))
	if a := composedReviewAttemptAt(t, next, fixed.start.Attempt); !slices.Contains(a.Findings, failure.ID) {
		t.Fatalf("corrective producer attempt %s lacks finding %s: %+v", a.ID, failure.ID, a.Findings)
	}
	revised := f.gitHome.Commit(t, "input", map[string]string{"input.txt": "corrected\n"}, "Correct the input")
	if base := git.Run(repository, "git", "merge-base", earlyHead, revised); base != first {
		t.Fatalf("unjoined head %s and revised input %s share %s, want original input %s", earlyHead, revised, base, first)
	}
	fixedReport := f.report(fixed, report.Facts{Summary: "Publish the corrected input", Commit: revised, Body: `{}`})
	recheck := f.nextWorkerDelivery(reviewer)
	currentReview := f.workflow("revised-check-launch", issue.Key)
	f.assertStart(recheck, issue.Key, currentReview.slot(t, "check-input"))
	if a := composedReviewAttemptAt(t, currentReview, recheck.start.Attempt); !a.launchedAt(recheck.start, revised) ||
		!slices.Equal(a.Inputs, []composedReviewInput{{Attempt: fixedReport.Run, Attests: true}}) {
		t.Fatalf("the second checker did not read the corrective producer at %s: %+v", revised, a)
	}
	dependent["needs"] = []string{"input", "attestation-head", "review-head"}
	f.selectAs("select-attested-input", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, producer, dependent, check, head, headReview, sink), http.StatusOK)
	keepEarly("dependent-keeps-its-input-after-plan-selection")
	passed := f.submitWorkerReport(recheck, composedWorkerReportInput{Replay: true,
		Facts: report.Facts{Summary: "Pass the corrected input", Commit: revised, Verdict: "pass", Body: `{}`}})
	f.assertStandingVerdict("corrected-attestation-stands", issue.Key, passed)
	attestedNotice := f.readInputNotice(early, composedInputNoticeRequest{
		InputAttempt: fixedReport.Run, Receipt: passed.ID, Change: "was attested", DependentTask: dependentSlot.ID,
	})
	if attestedNotice.Revision != revised || attestedNotice.ID == "" || attestedNotice.ID == failedNotice.ID {
		t.Fatalf("the original implementer observed the wrong revised attestation: %+v, want %s", attestedNotice, revised)
	}
	composedCapture(t, f.name+"-original-worker-notices.json", []composedInputNoticeObservation{failedNotice, attestedNotice})
	keepEarly("dependent-after-revised-attestation")

	author := f.worker(f.home, issue.Key, claim.RoleImplementer, input.start.Claim, early.start.Claim)
	headSlot := f.workflow("attestation-head-author", issue.Key).slot(t, "attestation-head")
	f.assertStart(author, issue.Key, headSlot)
	authorCopy := t.TempDir()
	git.Run(repository, "git", "worktree", "add", "--detach", authorCopy, revised)
	if err := os.WriteFile(filepath.Join(authorCopy, "review-note.md"), []byte("The review covers the corrected input.\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git.Run(authorCopy, "git", "add", "review-note.md")
	git.With("GIT_AUTHOR_NAME="+author.start.Session, "GIT_AUTHOR_EMAIL="+author.start.Session+"@example.invalid").
		Run(authorCopy, "git", "commit", "-m", "Record the corrected input's review note")
	attested := git.Run(authorCopy, "git", "rev-parse", "HEAD")
	git.Run(repository, "git", "branch", "attestation-head", attested)
	parent := git.Run(repository, "git", "rev-parse", attested+"^")
	producerHead := f.gitHome.Head(t, "input")
	if parent != revised || producerHead != revised {
		t.Fatalf("the attestation head %s has parent %s and producer branch %s, want both at %s", attested, parent, producerHead, revised)
	}
	if gitAuthor := git.Run(repository, "git", "show", "-s", "--format=%an", attested); gitAuthor != author.start.Session {
		t.Fatalf("the attestation head %s was written by %q, want joiner session %s", attested, gitAuthor, author.start.Session)
	}
	headReport := f.report(author, report.Facts{Summary: "Publish the review note with the corrected input", Commit: attested, Body: `{}`})
	attester := f.worker(f.home, issue.Key, claim.RoleReviewer, reviewer.start.Claim)
	reviewHead := f.workflow("review-of-attestation-head", issue.Key)
	reviewSlot := reviewHead.slot(t, "review-head")
	f.assertStart(attester, issue.Key, reviewSlot)
	if a := composedReviewAttemptAt(t, reviewHead, attester.start.Attempt); !a.launchedAt(attester.start, attested) ||
		!slices.Equal(a.Inputs, []composedReviewInput{{Attempt: headReport.Run, Attests: true}}) {
		t.Fatalf("the independent reviewer did not launch at the attestation head %s: %+v", attested, a)
	}
	headPass := f.report(attester, report.Facts{Summary: "Independently review the exact head with the note", Commit: attested, Verdict: "pass", Body: `{}`})
	f.assertStandingVerdict("exact-attestation-head-stands", issue.Key, headPass)
	keepEarly("dependent-remains-on-the-early-attempt-after-review")

	tree := git.Run(repository, "git", "merge-tree", "--write-tree", earlyHead, revised)
	submitted := git.Run(repository, "git", "commit-tree", tree, "-p", earlyHead, "-p", revised, "-m", "Join only the corrected producer commit")
	git.Run(repository, "git", "update-ref", "refs/heads/"+dependentBranch, submitted, earlyHead)
	tree = git.Run(repository, "git", "merge-tree", "--write-tree", submitted, attested)
	joined := git.Run(repository, "git", "commit-tree", tree, "-p", submitted, "-p", attested, "-m", "Join the independently attested head")
	git.Run(repository, "git", "update-ref", "refs/heads/"+dependentBranch, joined, submitted)
	if base := git.Run(repository, "git", "merge-base", submitted, attested); base != revised {
		t.Fatalf("the submitted head %s and attested head %s share %s, want only the corrected producer revision %s",
			submitted, attested, base, revised)
	}
	if tip := f.gitHome.Head(t, dependentBranch); tip != joined || tip == submitted {
		t.Fatalf("branch %s has tip %s, want the unreported join %s beyond submitted head %s", dependentBranch, tip, joined, submitted)
	}
	stale := f.submitWorkerReport(early, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Report the dependent head without the independently attested revision", Commit: submitted, Body: `{}`}})
	after := f.workflow("dependent-result-without-its-current-input", issue.Key)
	if a := composedReviewAttemptAt(t, after, early.start.Attempt); a.Report == nil || a.Report.ID != stale.ID ||
		a.Report.Commit != submitted || a.Decision != string(report.TaskStale) || a.PassStands {
		t.Fatalf("the dependent report at %s gained standing from the unreported branch tip %s containing %s: %+v", submitted, joined, attested, a)
	}
	if slot := after.slot(t, "finish"); slot.Ready || slot.Attempt != "" {
		t.Fatalf("an obsolete dependent report advanced downstream work: %+v", slot)
	}
	retry := f.nextWorkerDelivery(early)
	correction := f.workflow("dependent-returns-with-current-input", issue.Key)
	f.assertStart(retry, issue.Key, correction.slot(t, "dependent"))
	wantInputs := []composedReviewInput{{Attempt: fixedReport.Run}, {Attempt: headReport.Run}, {Attempt: headPass.Run}}
	if a := composedReviewAttemptAt(t, correction, retry.start.Attempt); len(a.Inputs) != len(wantInputs) ||
		slices.ContainsFunc(wantInputs, func(input composedReviewInput) bool { return !slices.Contains(a.Inputs, input) }) {
		t.Fatalf("corrective dependent inputs = %+v, want %+v", a.Inputs, wantInputs)
	}
	if a := composedReviewAttemptAt(t, correction, headPass.Run); !slices.Contains(a.PassedFor, headSlot.Key) {
		t.Fatalf("the attestation at %s did not independently pass task %s: %+v", attested, headSlot.Key, a)
	}
	if !slices.Contains(strings.Split(retry.brief, "\n"), branchInstruction) {
		t.Fatalf("the resumed worker's brief does not name dependent branch %s: %q", dependentBranch, retry.brief)
	}
	for _, key := range []string{headSlot.Key, reviewSlot.Key} {
		if !strings.Contains(retry.brief, "\n\nInput "+key+" at "+attested+": ") {
			t.Fatalf("the resumed worker's brief omits the exact revision %s of input %s: %q", attested, key, retry.brief)
		}
	}
	composedCapture(t, f.name+"-returned-dependent-brief.json", retry.brief)
	accepted := f.report(retry, report.Facts{Summary: "Report the dependent head joined with the independently attested revision", Commit: joined, Body: `{}`})
	git.Run(repository, "git", "merge-base", "--is-ancestor", submitted, accepted.Commit)
	git.Run(repository, "git", "merge-base", "--is-ancestor", attested, accepted.Commit)
	f.assertStandingVerdict("corrected-dependent-stands", issue.Key, accepted)
	downstream := f.worker(f.home, issue.Key, claim.RoleImplementer, input.start.Claim, early.start.Claim, author.start.Claim)
	f.assertStart(downstream, issue.Key, f.workflow("corrected-dependent-releases-downstream", issue.Key).slot(t, "finish"))
	if !strings.Contains(downstream.brief, "\n\nInput "+dependentSlot.Key+" at "+accepted.Commit+": ") {
		t.Fatalf("the downstream worker did not receive the dependent's accepted revision %s: %q", accepted.Commit, downstream.brief)
	}
	f.finish([]composedWorkerStart{input.start, early.start, reviewer.start, fixed.start, recheck.start, author.start, attester.start, retry.start, downstream.start},
		[]report.Receipt{firstReport, failure, fixedReport, passed, headReport, headPass, stale, accepted})
}

func (f *composedOutside) logComposedInputReturn(producer composedWorkerStart, failure report.Receipt) {
	t := f.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	var daemonState string
	err := f.home.pool.QueryRow(ctx, `select jsonb_build_object(
		'claim', (select jsonb_build_object('state', c.state, 'generation', c.generation, 'session', c.session,
			'delivery', d.delivery_id, 'delivery_launch', d.task_launch, 'confirmed_at', d.confirmed_at,
			'last_turn_start', c.last_turn_start, 'last_turn_end', c.last_turn_end)
			from claims c left join pending_task_deliveries d on d.claim_token = c.token where c.token = $1),
		'takes', (select coalesce(jsonb_agg(jsonb_build_object('team_run', r.team_run,
			'readiness_revision', r.readiness_revision, 'refused', r.refused, 'attempt', r.attempt,
			'request_id', r.request_id) order by r.readiness_revision, r.team_run), '[]'::jsonb)
			from task_take_requests r where r.issue = $2 and r.task_key = $3),
		'launches', (select coalesce(jsonb_agg(jsonb_build_object('attempt', l.attempt, 'launch', l.launch,
			'claim', l.claim_token, 'generation', l.process_generation, 'session', l.session, 'binding', l.binding_id,
			'ended_at', l.ended_at) order by l.attempt, l.launch), '[]'::jsonb)
			from task_agent_launches l where l.issue = $2 and l.task_key = $3))::text`,
		producer.Claim, producer.Issue, producer.Task).Scan(&daemonState)
	if err != nil {
		t.Logf("810 producer return daemon state UNKNOWN for claim %s: %v", producer.Claim, err)
	} else {
		t.Logf("810 producer return daemon state for task %s on claim %s: %s", producer.Task, producer.Claim, daemonState)
	}

	readCtx, stopRead := context.WithTimeout(t.Context(), 5*time.Second)
	defer stopRead()
	req, err := http.NewRequestWithContext(readCtx, http.MethodGet, f.origin+"/api/v2/issues/"+producer.Issue+"/workflow", nil)
	if err != nil {
		t.Logf("810 producer return Dispatch request UNKNOWN for %s: %v", producer.Issue, err)
		return
	}
	resp, err := f.clients[f.home].Do(req)
	if err != nil {
		t.Logf("810 producer return Dispatch response UNKNOWN for %s: %v", producer.Issue, err)
		return
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Logf("810 producer return Dispatch state UNKNOWN for %s: HTTP %d, read error %v, body %.1024s", producer.Issue, resp.StatusCode, err, body)
		return
	}
	var snapshot dispatch.WorkflowSnapshot
	if err := json.Unmarshal(body, &snapshot); err != nil || snapshot.Issue != producer.Issue || len(snapshot.Tasks) == 0 {
		t.Logf("810 producer return Dispatch state UNKNOWN for %s: issue=%q tasks=%d decode=%v", producer.Issue, snapshot.Issue, len(snapshot.Tasks), err)
		return
	}
	t.Logf("810 producer return Dispatch workflow %s revision %d open=%t status=%s failure=%s rounds=%+v",
		snapshot.Issue, snapshot.Revision, snapshot.Open, snapshot.Status, failure.ID, snapshot.FailureRounds)
	slotIndex := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.Key == producer.Task })
	if slotIndex < 0 {
		t.Logf("810 producer return Dispatch slot UNKNOWN for %s at revision %d", producer.Task, snapshot.Revision)
	} else {
		slot := snapshot.Tasks[slotIndex]
		t.Logf("810 producer return Dispatch slot %s attempt=%s readiness=%d ready=%t launch_ready=%t release_required=%t closed=%t",
			slot.Key, slot.Attempt, slot.ReadinessRevision, slot.Ready, slot.LaunchReady, slot.ReleaseRequired, slot.ClosedAt != nil)
	}
	for _, a := range snapshot.Attempts {
		if a.TaskKey == producer.Task || a.ID == failure.Run {
			t.Logf("810 producer return Dispatch attempt %s task=%s previous=%s current=%t decision=%s delivered=%t findings=%v launches=%+v",
				a.ID, a.TaskKey, a.Previous, a.Current, a.Decision, a.Delivered, a.Findings, a.Launches)
		}
	}
}
