//go:build e2e

package daemon

import (
	"cmp"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	reviewPassJoinedQuiet     = 3 * time.Second
	reviewPassJoinedRoundEnd  = 10 * time.Second
	reviewPassJoinedReadiness = 30 * time.Second
)

//nolint:paralleltest // the composed fixture sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestAReviewPassWithOnlyMergeChecksLeftStartsOwnerAcceptanceLive(t *testing.T) {
	reviewPassJoined(t, "review-pass-merge-only-joined", false)
}

//nolint:paralleltest // the composed fixture sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestAReviewPassWaitsForQueuedCIOKBeforeOwnerAcceptanceLive(t *testing.T) {
	reviewPassJoined(t, "review-pass-ci-ok-joined", true)
}

type reviewPassJoinedRound struct {
	f              *composedOutside
	listener       *statesListener
	pull           composedPull
	owner          <-chan composedOwnerAcceptance
	work, reviewer composedWorker
}

func reviewPassJoined(t *testing.T, name string, ciOK bool) {
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", cmp.Or(os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR"), t.TempDir()))
	}
	r := reviewPassJoinedStart(t, name)
	f, pull := r.f, r.pull

	implementation := f.submitWorkerReport(r.work, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Work proposed for review", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}})
	r.reviewer = f.worker(f.home, pull.issue, claim.RoleReviewer)
	firstReview := f.workflow("first-review", pull.issue)
	f.assertStart(r.reviewer, pull.issue, firstReview.slot(t, "review"))
	if attempt := composedReviewAttemptAt(t, firstReview, r.reviewer.start.Attempt); !attempt.Current || !attempt.launchedAt(r.reviewer.start, pull.head) {
		t.Fatalf("the first reviewer is not live on its attempt at H %s before the App approval: %+v", pull.head, attempt)
	}
	appApproval := f.reviewPassAppApproval(r.reviewer, pull)
	f.reviewPassGitHubReview(r.listener, pull, "submitted", appApproval)
	approved := f.workflow("after-app-approval", pull.issue)
	if a := composedReviewAttemptAt(t, approved, r.reviewer.start.Attempt); !a.Current || a.Report != nil || a.PassStands || a.Decision != "" ||
		approved.slot(t, "review").Attempt != r.reviewer.start.Attempt || approved.slot(t, composedReviewOwner).Ready ||
		approved.slot(t, "a").Attempt != r.work.start.Attempt {
		t.Fatalf("the review App's approval of H %s settled the live reviewer's unreported review: %+v", pull.head, a)
	}
	r.requireNoOwnerPrompt("after the review App's approval of H")

	failed := f.submitWorkerReport(r.reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Fix the missing widget case", Commit: pull.head, Verdict: "fail", FailedTasks: []string{"a"}, Body: `{"finding":"No widget case"}`}})
	f.reviewPassGitHubReview(r.listener, pull, "submitted", composedPersonReview(pull.head, "approved", 812))
	r.requireFailureHolds(failed)

	next := f.nextWorkerDelivery(r.work)
	returned := f.workflow("returned-implementation", pull.issue)
	f.assertStart(next, pull.issue, returned.slot(t, "a"))
	if rerun := composedReviewAttemptAt(t, returned, next.start.Attempt); next.start.Attempt == r.work.start.Attempt ||
		next.start.Session != r.work.start.Session || !slices.Contains(rerun.Findings, failed.ID) {
		t.Fatalf("the implementer's session %s did not receive the failed review %s under a new attempt of a: %+v", r.work.start.Session, failed.ID, rerun)
	}

	original := pull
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
	f.deliveryObservation(r.listener, "synchronize", pull, pull.object)
	testwait.Eventually(t, "Dispatch to record H2 on the pull", func() bool {
		return slices.ContainsFunc(f.workflow("corrected-pull-head", pull.issue).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		})
	})
	r.pull = pull
	second := f.report(next, report.Facts{Summary: "Fix the reviewed widget case", Commit: pull.head, Body: `{}`, PullRequest: pull.result()})
	reviewer := r.secondReviewer()
	f.assertStart(reviewer, pull.issue, f.workflow("second-review", pull.issue).slot(t, "review"))
	ready := composedReviewAttemptAt(t, f.workflow("second-review-input", pull.issue), reviewer.start.Attempt)
	if reviewer.start.Attempt == r.reviewer.start.Attempt || reviewer.start.Session != r.reviewer.start.Session ||
		!ready.launchedAt(reviewer.start, pull.head) || !slices.Equal(ready.Inputs, []composedReviewInput{{Attempt: second.Run, Attests: true}}) {
		t.Fatalf("the reviewer's session did not start the second review at H2 %s on the returned input %s: %+v", pull.head, second.Run, ready)
	}

	reason, pending := "merge_checks_pending", []string{"Dispatch verification", "merge-window"}
	if ciOK {
		reason, pending = "checks_pending", []string{"ci-ok"}
		f.reviewPassChecks(r.listener, pull, []composedReviewCheck{{name: "ci-ok", state: "queued", id: 831}})
	} else {
		f.reviewPassChecks(r.listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "in_progress", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
	}
	r.requireAssessment("before-the-reviewers-pass", reviewer, nil, false, "")
	r.requireNoOwnerPrompt("before the reviewer's pass at H2")
	accepted := f.report(reviewer, report.Facts{Summary: "The widget correction passes review", Commit: pull.head, Verdict: "pass", Body: `{"finding":"Widget case now covered"}`})
	r.requireAssessment("after-the-reviewers-pass", reviewer, &accepted, !ciOK, reason, pending...)
	var frame composedOwnerAcceptance
	if ciOK {
		r.requireNoOwnerPrompt("while ci-ok is queued after the reviewer's pass")
	} else {
		frame = r.requireOwnerStart("owner-start-with-merge-checks-left", accepted)
	}

	f.reviewPassGitHubReview(r.listener, pull, "submitted", composedPersonReview(pull.head, "changes_requested", 813))
	dismissal := appApproval
	dismissal.State = "dismissed"
	f.reviewPassGitHubReview(r.listener, pull, "dismissed", dismissal)
	r.requireAssessment("after-the-request-for-changes-and-dismissal", reviewer, &accepted, !ciOK, reason, pending...)
	if ciOK {
		r.requireNoOwnerPrompt("after the request for changes and the dismissal while ci-ok is queued")
		f.reviewPassGitHubReview(r.listener, pull, "submitted", composedPersonReview(pull.head, "approved", 814))
		r.requireAssessment("after-a-persons-approval-of-h2", reviewer, &accepted, false, reason, pending...)
		r.awaitStoredReadiness("ci-ok")
		r.requireNoOwnerPrompt("while Dispatch holds H2's readiness with ci-ok queued")
		f.reviewPassChecks(r.listener, pull, []composedReviewCheck{{name: "ci-ok", state: "completed", conclusion: "success", id: 831}})
		testwait.WithinPolling(t, 20*time.Second, testwait.Poll, "Dispatch to settle the same review after ci-ok", func() bool {
			attempt := composedReviewAttemptAt(t, f.workflow("settling-ci-ok", pull.issue), reviewer.start.Attempt)
			return attempt.PassStands && attempt.Report != nil && attempt.Report.ID == accepted.ID
		})
		r.requireAssessment("after-ci-ok-passes", reviewer, &accepted, true, "checks_complete")
		r.requireOwnerStart("owner-start-after-ci-ok-passes", accepted)
		if _, read := f.pullObservations.Load(fmt.Sprintf("/dismissal-reads/review-%d", appApproval.ID)); !read {
			t.Fatal("Dispatch did not read the dismissed App review by its node ID")
		}
	} else {
		if slot := f.workflow("owner-after-github-updates", pull.issue).slot(t, composedReviewOwner); slot.Attempt != frame.TaskLaunch.Attempt {
			t.Fatalf("the request for changes and the dismissal moved owner acceptance from %s: %+v", frame.TaskLaunch.Attempt, slot)
		}
		f.reviewPassChecks(r.listener, pull, []composedReviewCheck{
			{name: "merge-window", state: "completed", conclusion: "success", id: 832},
			{name: "Dispatch verification", state: "queued", id: 833},
		})
		r.requireAssessment("after-merge-window-passes", reviewer, &accepted, true, reason, "Dispatch verification")
	}
	r.requireNoOwnerPrompt("after owner acceptance started once")
	if !t.Failed() {
		f.finish([]composedWorkerStart{r.work.start, r.reviewer.start, next.start, reviewer.start},
			[]report.Receipt{implementation, failed, second, accepted})
	}
}

func reviewPassJoinedStart(t *testing.T, name string) *reviewPassJoinedRound {
	t.Helper()
	window := &rankWindow{t: t, server: t.TempDir()}
	windowRemote := filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
	if err := os.MkdirAll(filepath.Dir(windowRemote), 0o755); err != nil {
		t.Fatal(err)
	}
	reviews := new(githubReviews)
	f := newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") || !strings.HasSuffix(req.URL.Path, "/reviews") {
			return false
		}
		if req.Method == http.MethodPost && req.Header.Get("Authorization") != "Bearer "+workflowAppToken {
			http.Error(w, "Only the review App may post a review here.", http.StatusForbidden)
			return true
		}
		return reviews.serve(w, req)
	}, true, "DISPATCH_APP_ID=1", "DISPATCH_MERGE_WINDOW_REPOS="+composedSourceRepo, "DISPATCH_MERGE_WINDOW_WORKER_URL="+window.startWorker())
	if err := os.Symlink(f.gitHome.Dir(), windowRemote); err != nil {
		t.Fatal(err)
	}
	issue := f.issue(f.home, "Review pass witness", "backlog", "")
	listener := f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	f.admitWithApprovedSpec(f.home, issue)
	owner := f.watchOwnerPrompts(issue.Key)
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	f.reviewPassRequireMergeWindow(pull)
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.Eventually(t, "Dispatch to store the opened pull at H", func() bool {
		var stored bool
		err := db.QueryRow(t.Context(), `select exists (
			select from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3 and state = 'open' and issue_key = $4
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
	acceptance := composedTaskAs(composedReviewOwner, "acceptance")
	acceptance["agent"], acceptance["attests"] = "owner", []string{"review"}
	team := f.planTeam(f.home, issue.Key)
	plan := f.publishPlan("review-pass-plan-document", team, issue.Key, composedPlanMarkdown("a", "review", composedReviewOwner))
	f.selectAs("review-pass-selected-plan", team, issue.Key, uuid.NewString(),
		composedPlanBody("owner", plan, 1, build, technical, acceptance), http.StatusOK)
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("first-implementation", issue.Key).slot(t, "a"))
	return &reviewPassJoinedRound{f: f, listener: listener, pull: pull, owner: owner, work: work}
}

func (r *reviewPassJoinedRound) secondReviewer() composedWorker {
	f, t := r.f, r.f.t
	t.Helper()
	prior := r.reviewer.start
	type observed struct {
		message composedWorkerMessage
		err     error
	}
	delivered := make(chan observed, 1)
	go func() {
		var message composedWorkerMessage
		err := r.reviewer.output.Decode(&message)
		delivered <- observed{message, err}
	}()
	ended := ""
	deadline := time.Now().Add(time.Minute)
	for {
		if slices.ContainsFunc(f.workerRuntimes[f.home].launchesFor(prior.Issue), func(launch composedLaunch) bool {
			return launch.spec.Claim == prior.Claim && launch.spec.Generation > prior.Generation
		}) {
			restart, ok := any(f).(interface {
				restartedWorker(*personHandoverRig, composedWorker, string) composedWorker
			})
			if !ok {
				t.Fatalf("the runtime started another process of the reviewer's claim %s for the second review at H2 %s, and the fixture cannot attach to it",
					prior.Claim, r.pull.head)
			}
			return restart.restartedWorker(f.home, r.reviewer, r.pull.head)
		}
		select {
		case got := <-delivered:
			if got.err != nil || got.message.Error != "" {
				ended, delivered = fmt.Sprintf("%s (%v)", got.message.Error, got.err), nil
				break
			}
			start := got.message.Start
			if start == nil || start.PID != prior.PID || start.Session != prior.Session || start.Claim != prior.Claim ||
				start.Generation != prior.Generation || start.Issue != prior.Issue || start.Task != prior.Task ||
				start.Attempt == prior.Attempt || start.Delivery == prior.Delivery {
				t.Fatalf("the reviewer's process did not get a new delivery for the second review: previous %+v, next %+v", prior, start)
			}
			start.StartTicks = prior.StartTicks
			worker := r.reviewer
			worker.start, worker.reused = *start, true
			composedCapture(t, f.name+"-reused-start-"+start.Attempt+".json", start)
			return worker
		case <-time.After(testwait.Poll):
		}
		if time.Now().After(deadline) {
			t.Fatalf("the runtime neither gave the reviewer's process %d the second review nor started another process of its claim %s: the process ended %q. %s",
				prior.PID, prior.Claim, ended, r.reviewer.printed())
		}
	}
}

func (r *reviewPassJoinedRound) requireFailureHolds(failed report.Receipt) {
	t := r.f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	deadline := time.Now().Add(reviewPassJoinedQuiet)
	broken, launched := "", ""
	for {
		var stored string
		err = db.QueryRow(t.Context(), `select coalesce(task_decision, '') from workflow_run_reports where id = $1::uuid`, failed.ID).Scan(&stored)
		if err != nil {
			t.Fatalf("read the stored decision of the failed report %s: %v", failed.ID, err)
		}
		view := r.f.workflow("after-the-persons-approval-of-h", r.pull.issue)
		outcome := composedReviewAttemptAt(t, view, r.reviewer.start.Attempt)
		acceptance, work := view.slot(t, composedReviewOwner), view.slot(t, "a")
		select {
		case frame := <-r.owner:
			launched = fmt.Sprintf("owner acceptance launched at H %s: %+v;", r.pull.head, frame.TaskLaunch)
		default:
		}
		if launched != "" || stored != "fail" || outcome.Report == nil || outcome.Report.ID != failed.ID || outcome.Report.Verdict != "fail" ||
			outcome.Report.Commit != r.pull.head || outcome.Decision != "fail" || outcome.PassStands || acceptance.Ready || acceptance.Attempt != "" {
			if broken == "" {
				deadline = time.Now().Add(reviewPassJoinedRoundEnd)
			}
			broken = fmt.Sprintf("review %+v", outcome)
		}
		if broken != "" && (launched != "" || time.Now().After(deadline)) {
			t.Fatalf("the authored failure did not retain its original verdict or held acceptance: %s Dispatch stored the failed report's decision as %q; implementation %+v (first attempt %s) acceptance %+v %s",
				launched, stored, work, r.work.start.Attempt, acceptance, broken)
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(250 * time.Millisecond)
	}
}

func (r *reviewPassJoinedRound) awaitStoredReadiness(check string) {
	t := r.f.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	began := time.Now()
	deadline := began.Add(reviewPassJoinedReadiness)
	for {
		var stored, invalidated string
		var current bool
		err := db.QueryRow(t.Context(), `
			select coalesce(f.github_readiness::text, ''), coalesce(f.github_readiness_invalidated_at::text, ''), coalesce(
				f.github_readiness->>'head' = $3
				and f.github_readiness->'rules'->'required' ? $4
				and f.github_readiness->'head_checks'->>'commit' = $3
				and exists (select from jsonb_array_elements(f.github_readiness->'head_checks'->'contexts') c
					where c->>'name' = $4 and upper(coalesce(c->>'state', '')) <> 'COMPLETED')
				and (f.github_readiness->>'read_at')::timestamptz >= coalesce(f.github_readiness_invalidated_at, '-infinity'), false)
			from pull_request_window_facts f where lower(f.repo) = $1 and f.number = $2`,
			composedSourceRepo, r.pull.number, r.pull.head, check).Scan(&stored, &invalidated, &current)
		if err != nil && err != pgx.ErrNoRows {
			t.Fatal(err)
		}
		if current {
			t.Logf("Dispatch stored the readiness of pull %d at H2 under known rules %s after the wait began", r.pull.number, time.Since(began))
			composedCapture(t, r.f.name+"-stored-readiness.json", map[string]any{"head": r.pull.head, "readiness": stored})
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("Dispatch did not store the GitHub readiness of pull %d at H2 %s under known rules with %s not yet completed: invalidated %s readiness %s",
				r.pull.number, r.pull.head, check, invalidated, stored)
		}
		time.Sleep(testwait.Poll)
	}
}

func (r *reviewPassJoinedRound) requireNoOwnerPrompt(when string) {
	t := r.f.t
	t.Helper()
	select {
	case frame := <-r.owner:
		t.Fatalf("owner acceptance was launched %s: %+v", when, frame.TaskLaunch)
	case <-time.After(reviewPassJoinedQuiet):
	}
}

func (r *reviewPassJoinedRound) requireOwnerStart(label string, review report.Receipt) composedOwnerAcceptance {
	t := r.f.t
	t.Helper()
	var frame composedOwnerAcceptance
	select {
	case frame = <-r.owner:
	case <-time.After(20 * time.Second):
		t.Fatalf("owner acceptance did not start on %s at H2 %s after the reviewer's pass %s", r.pull.issue, r.pull.head, review.ID)
	}
	view := r.f.workflow(label, r.pull.issue)
	slot := view.slot(t, composedReviewOwner)
	launch := frame.TaskLaunch
	if launch == nil || launch.Issue != r.pull.issue || launch.Task != slot.Key || launch.Attempt != slot.Attempt {
		t.Fatalf("the architect received owner acceptance for another task: got %+v, want %+v", launch, slot)
	}
	attempt := composedReviewAttemptAt(t, view, launch.Attempt)
	owner := r.f.home.architects[r.pull.issue]
	if !slices.Contains(attempt.Inputs, composedReviewInput{Attempt: review.Run, Attests: true}) ||
		!attempt.launchedAt(composedWorkerStart{Launch: launch.Launch, Session: owner.session}, r.pull.head) {
		t.Fatalf("owner acceptance did not start in %s on pull %d at H2 %s with the reviewer's pass %s: %+v",
			owner.session, r.pull.number, r.pull.head, review.ID, attempt)
	}
	composedCapture(t, r.f.name+"-"+label+".json", map[string]any{
		"session": owner.session, "launch": launch, "review": review.ID, "head": r.pull.head, "delivery": frame.DeliveryID,
	})
	return frame
}

func (r *reviewPassJoinedRound) requireAssessment(label string, reviewer composedWorker, receipt *report.Receipt, standing bool, reason string, checks ...string) {
	t := r.f.t
	t.Helper()
	view := r.f.workflow(label, r.pull.issue)
	got := composedReviewAttemptAt(t, view, reviewer.start.Attempt)
	if receipt == nil {
		if got.Report != nil || got.PassStands {
			t.Fatalf("%s: Dispatch settled the review without a report: %+v", label, got)
		}
		return
	}
	if len(got.CheckRead) != 1 {
		t.Errorf("%s: Dispatch returned review checks %+v, want one reading for pull %d at %s", label, got.CheckRead, r.pull.number, r.pull.head)
	} else if read := got.CheckRead[0]; read.Repository != composedSourceRepo || read.Number != r.pull.number || read.Head != r.pull.head ||
		read.Reason != reason || !slices.Equal(read.Checks, checks) {
		t.Errorf("%s: Dispatch read review checks %+v, want pull %d at %s with reason %s and checks %v",
			label, read, r.pull.number, r.pull.head, reason, checks)
	}
	if got.Report == nil || got.Report.ID != receipt.ID || got.Report.Commit != r.pull.head ||
		got.Report.Verdict != "pass" || got.PassStands != standing {
		t.Errorf("%s: actual Dispatch report decision %q, stands=%t, receipt=%+v; want the reviewer's pass %s, stands=%t",
			label, got.Decision, got.PassStands, got.Report, receipt.ID, standing)
	}
	if acceptance := view.slot(t, composedReviewOwner); !standing && (acceptance.Ready || acceptance.Attempt != "") {
		t.Errorf("%s: owner acceptance is released while ci-ok is queued: %+v", label, acceptance)
	}
}
