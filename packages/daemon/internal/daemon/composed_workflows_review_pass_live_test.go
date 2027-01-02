//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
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
	r := composedReviewFailure(t, "review-pass-first", true)
	r.fixture.finish([]composedWorkerStart{r.work.start, r.review.start, r.next.start}, []report.Receipt{r.implementation, r.failure})
}

func composedReviewPassMergeOnly(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-merge-only", false, false, nil)
}

func composedReviewPassCIOK(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok", true, false, nil)
}

func composedReviewPassCIOKAfterMerge(t *testing.T) {
	composedReviewPassSecond(t, "review-pass-ci-ok-after-merge", true, true, nil)
}

func composedReviewPassSecond(t *testing.T, name string, ciOK, mergeBeforeCompletion bool, afterClose func(*composedOutside, string)) {
	t.Helper()
	r := composedReviewFailure(t, name, afterClose == nil)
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
	if afterClose == nil {
		f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "changes_requested", 813))
		dismissal := r.appApproval
		dismissal.State = "dismissed"
		f.reviewPassGitHubReview(listener, pull, "dismissed", dismissal)
		requireAssessment("after-external-request-and-dismissal", &accepted, !ciOK, reason, pending...)
	}
	if ciOK {
		if mergeBeforeCompletion {
			f.landDeliveryPull(listener, "merged-while-review-waits", pull, true)
			f.waitForMergedReviewChecks(pull)
			requireAssessment("merged-while-ci-ok-queued", &accepted, false, reason, pending...)
			if state := f.readClose("close-held-while-ci-ok-queued", pull.issue); state.State != "open" || state.Disposition != nil {
				t.Fatalf("the protected merge closed %s while required ci-ok was queued: %+v", pull.issue, state)
			}
		} else {
			f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 814))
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
				if afterClose != nil {
					afterClose(f, pull.issue)
				}
			} else if _, read := f.pullObservations.Load(fmt.Sprintf("/dismissal-reads/review-%d", r.appApproval.ID)); !read {
				t.Fatal("Dispatch did not read the dismissed App review by its node ID")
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
	f.reportOwnerAcceptance(pull, frame)
	f.observeAutomaticVerifiedClose(pull.issue)
}

func (f *composedOutside) reportOwnerAcceptance(pull composedPull, frame composedOwnerAcceptance) {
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
}

func (f *composedOutside) observeAutomaticVerifiedClose(issue string) {
	t := f.t
	t.Helper()

	var closed composedCloseState
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to request verified close after acceptance", func() bool {
		closed = f.readClose("automatic-verified-close", issue)
		return closed.State == "closed"
	})
	actor := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if closed.Disposition == nil || *closed.Disposition != "verified" || closed.Request == nil ||
		closed.Request.Outcome != "closed" || closed.Request.Issue != issue || closed.Request.Actor != actor {
		t.Fatalf("the daemon did not record verified close for the accepted change: %+v", closed)
	}
	f.verifiedCloseEvent(issue, closed.Request.RequestID, actor)
}

func composedReviewGitHub(t *testing.T, w http.ResponseWriter, req *http.Request, name string, repo *githubtest.GitRepo, observations *sync.Map) {
	g := rankWindowGitHub{t: t, repo: composedSourceRepo, base: repo.Head(t, "main"), pulls: make(map[int]rankWindowPull),
		requiredCheck: "Dispatch verification", reviewNodes: make(map[string]map[string]any),
		dismissalRead: func(id string) { observations.Store("/dismissal-reads/"+id, true) }}
	if strings.HasPrefix(name, "review-pass-ci-ok") {
		g.requiredCheck = "ci-ok"
	}
	prefix := "/repos/" + composedSourceRepo + "/pulls/"
	observations.Range(func(key, value any) bool {
		path := key.(string)
		number, err := strconv.Atoi(strings.TrimPrefix(path, prefix))
		if err != nil {
			return true
		}
		pull := value.(map[string]any)
		head, base := pull["head"].(map[string]any), pull["base"].(map[string]any)
		sha, state := head["sha"].(string), strings.ToUpper(pull["state"].(string))
		if pull["merged"] == true {
			state = "MERGED"
		}
		checkRuns, _ := observations.Load("/repos/" + composedSourceRepo + "/commits/" + sha + "/check-runs")
		runs, _ := checkRuns.(map[string]any)
		source, _ := runs["check_runs"].([]map[string]any)
		checks := make([]any, 0, len(source))
		for _, run := range source {
			checks = append(checks, map[string]any{"__typename": "CheckRun", "name": run["name"], "databaseId": run["id"],
				"status": strings.ToUpper(run["status"].(string)), "conclusion": strings.ToUpper(run["conclusion"].(string)),
				"startedAt": run["started_at"], "completedAt": run["completed_at"],
				"checkSuite": map[string]any{"app": map[string]any{"databaseId": run["app"].(map[string]any)["id"]}}})
		}
		reviews := []map[string]any{}
		var decision any
		observations.Range(func(key, value any) bool {
			if strings.HasPrefix(key.(string), path+"/opinion/") {
				review := value.(map[string]any)
				reviews = append(reviews, review)
				if review["state"] == "CHANGES_REQUESTED" ||
					decision == nil && review["state"] == "APPROVED" && review["commit"].(map[string]string)["oid"] == sha {
					decision = review["state"]
				}
			}
			return true
		})
		for _, review := range reviews {
			node := maps.Clone(review)
			node["pullRequest"] = map[string]any{"number": number, "headRefOid": sha, "reviewDecision": decision,
				"repository": map[string]string{"nameWithOwner": g.repo}}
			g.reviewNodes[review["id"].(string)] = node
		}
		fields := map[string]any{"state": state, "updatedAt": pull["updated_at"], "reviewDecision": decision, "reviews": nil,
			"fullDatabaseId": pull["id"], "repository": map[string]any{"fullDatabaseId": base["repo"].(map[string]any)["id"]},
			"baseRefOid": g.base, "baseRef": map[string]any{"target": map[string]string{"oid": g.base}},
			"reviewRequests":           map[string]int{"totalCount": 0},
			"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]bool{"hasNextPage": false}, "nodes": reviews},
			"readinessHead": map[string]any{"commit": map[string]string{"oid": sha}, "contexts": map[string]any{
				"totalCount": len(checks), "pageInfo": map[string]bool{"hasNextPage": false}, "nodes": checks}}}
		if state == "OPEN" {
			merge, err := repo.PreviewMerge(g.base, sha, pull["updated_at"].(string))
			if err != nil {
				t.Errorf("make the potential merge of %s into %s: %v", sha, g.base, err)
				return false
			}
			fields["potentialMergeCommit"] = map[string]any{"oid": merge, "readinessMerge": nil,
				"parents": map[string]any{"nodes": []map[string]string{{"oid": g.base}, {"oid": sha}}}}
		}
		g.pulls[number] = rankWindowPull{Number: number, Head: sha, HeadRef: head["ref"].(string), BaseRef: base["ref"].(string), fields: fields}
		return true
	})
	g.serve(w, req)
}

type composedReviewCheck struct {
	name, state, conclusion string
	id                      int
}

func (f *composedOutside) reviewPassChecks(listener *statesListener, pull composedPull, checks []composedReviewCheck, relatedPulls ...int) {
	f.t.Helper()
	now := time.Now().UTC()
	repo := map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source",
		"default_branch": "main", "owner": map[string]string{"login": "example-org"}}
	pulls := []map[string]any{{"number": pull.number}}
	for _, number := range relatedPulls {
		pulls = append(pulls, map[string]any{"number": number})
	}
	runs := make([]map[string]any, 0, len(checks))
	var deliveries []string
	for _, check := range checks {
		app := map[string]any{"id": 15368, "slug": "github-actions"}
		run := map[string]any{
			"id": check.id, "name": check.name, "head_sha": pull.head, "status": check.state,
			"conclusion": check.conclusion, "started_at": now.Format(time.RFC3339Nano),
			"html_url": fmt.Sprintf("https://github.com/%s/actions/runs/%d/job/%d", composedSourceRepo, check.id+1000, check.id),
			"app":      app, "pull_requests": pulls,
			"check_suite": map[string]any{"id": check.id + 100, "head_branch": pull.branch, "head_sha": pull.head, "created_at": now.Format(time.RFC3339Nano)},
			"output":      map[string]any{"title": nil, "summary": nil},
		}
		action := "created"
		if check.state == "completed" {
			action = "completed"
			run["completed_at"] = now.Format(time.RFC3339Nano)
		}
		runs = append(runs, run)
		f.pullObservations.Store("/repos/"+composedSourceRepo+"/commits/"+pull.head+"/check-runs",
			map[string]any{"total_count": len(runs), "check_runs": slices.Clone(runs)})
		delivery := fmt.Sprintf("%s-check-%d-%s", f.name, check.id, check.state)
		listener.postAs("check_run", delivery, map[string]any{
			"action": action, "repository": repo, "sender": map[string]string{"login": "github-actions[bot]", "type": "Bot"},
			"check_run": run, "installation": map[string]int{"id": 1},
		})
		deliveries = append(deliveries, delivery)
	}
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

func composedReviewFailure(t *testing.T, name string, checkGitHubReviews bool) composedFailedReview {
	t.Helper()
	var dispatchEnv []string
	var windowRemote string
	if checkGitHubReviews {
		window := &rankWindow{t: t, server: t.TempDir()}
		windowRemote = filepath.Join(window.server, filepath.FromSlash(composedSourceRepo)+".git")
		if err := os.MkdirAll(filepath.Dir(windowRemote), 0o755); err != nil {
			t.Fatal(err)
		}
		dispatchEnv = []string{
			"DISPATCH_APP_ID=1",
			"DISPATCH_MERGE_WINDOW_REPOS=" + composedSourceRepo,
			"DISPATCH_MERGE_WINDOW_WORKER_URL=" + window.startWorker(),
		}
	}
	reviews := new(githubReviews)
	f := newComposedOutsideOn(t, name, func(w http.ResponseWriter, req *http.Request) bool {
		if !checkGitHubReviews && stepReaderGitHub(w, req) {
			return true
		}
		if !strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/pulls/") || !strings.HasSuffix(req.URL.Path, "/reviews") {
			return false
		}
		if req.Method == http.MethodPost && req.Header.Get("Authorization") != "Bearer "+workflowAppToken {
			http.Error(w, "Only the review App may post a review here.", http.StatusForbidden)
			return true
		}
		return reviews.serve(w, req)
	}, true, dispatchEnv...)
	if windowRemote != "" {
		if err := os.Symlink(f.gitHome.Dir(), windowRemote); err != nil {
			t.Fatal(err)
		}
	}
	issue := f.issue(f.home, "Review pass witness", "backlog", "")
	listener := f.deliveryListener()
	activateCILaneLongAgo(t, f.board.database)
	f.pullObservations.Store("/repos/"+composedSourceRepo+"/collaborators/fixture-writer/permission",
		map[string]any{"permission": "write", "user": map[string]string{"login": "fixture-writer"}})
	f.workerRuntimes[f.home].ScriptPodRepository(f.home.architectToken(issue.Key), composedSourceRepo)
	f.home.boot()
	var ownerPrompts <-chan composedOwnerAcceptance
	if checkGitHubReviews {
		f.admitWithApprovedSpec(f.home, issue)
		if name != "review-pass-first" {
			ownerPrompts = f.watchOwnerPrompts(issue.Key)
		}
	}
	pull := f.openDeliveryPull(listener, issue.Key, claim.IssueBranch(issue.Key), "main")
	f.reviewPassRequireMergeWindow(pull)
	db, err := pgx.Connect(t.Context(), f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(t.Context())
	testwait.Eventually(t, "Dispatch to store the opened pull's head", func() bool {
		var stored bool
		err := db.QueryRow(t.Context(), `select exists (
			select 1 from pull_request_heads where lower(repo) = $1 and number = $2 and head_sha = $3
				and state = 'open' and (not $4 or issue_key = $5)
		)`, composedSourceRepo, pull.number, pull.head, checkGitHubReviews, issue.Key).Scan(&stored)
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
	if checkGitHubReviews {
		team := f.planTeam(f.home, issue.Key)
		plan := f.publishPlan("review-pass-plan-document", team, issue.Key, composedPlanMarkdown("a", "review", composedReviewOwner))
		f.selectAs("review-pass-selected-plan", team, issue.Key, uuid.NewString(),
			composedPlanBody("owner", plan, 1, build, technical, owner), http.StatusOK)
	} else {
		plan := f.document(issue.Key, "a", "review", composedReviewOwner)
		f.ownerPlan("review-pass-selected-plan", issue.Key, plan, 1, build, technical, owner)
		f.admitWithApprovedSpec(f.home, issue)
		if !slices.ContainsFunc(f.workflow("bound-pull", issue.Key).PullRequests, func(observed composedOutsidePull) bool {
			return observed.Repository == composedSourceRepo && observed.Number == pull.number && observed.Head == pull.head
		}) {
			t.Fatalf("the selected plan did not bind %s#%d at head %s", composedSourceRepo, pull.number, pull.head)
		}
		ownerPrompts = f.watchOwnerPrompts(issue.Key)
	}
	work := f.worker(f.home, issue.Key, claim.RoleImplementer)
	f.assertStart(work, issue.Key, f.workflow("first-implementation", issue.Key).slot(t, "a"))
	implementation := f.submitWorkerReport(work, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Work proposed for review", Commit: pull.head, Body: `{}`, PullRequest: pull.result()}})
	reviewer := f.worker(f.home, issue.Key, claim.RoleReviewer)
	firstReview := f.workflow("first-review", issue.Key)
	f.assertStart(reviewer, issue.Key, firstReview.slot(t, "review"))

	var appApproval githubReviewAnswer
	if checkGitHubReviews {
		if attempt := composedReviewAttemptAt(t, firstReview, reviewer.start.Attempt); !attempt.launchedAt(reviewer.start, pull.head) {
			t.Fatalf("the first live reviewer did not launch at %s: %+v", pull.head, attempt)
		}
		appApproval = f.reviewPassAppApproval(reviewer, pull)
		f.reviewPassGitHubReview(listener, pull, "submitted", appApproval)
		before := f.workflow("after-app-approval", issue.Key)
		if a := composedReviewAttemptAt(t, before, reviewer.start.Attempt); a.Report != nil || a.PassStands ||
			before.slot(t, composedReviewOwner).Ready || before.slot(t, "a").Attempt != work.start.Attempt {
			t.Fatalf("the review App approval settled an unreported review: %+v", a)
		}
	}
	failed := f.submitWorkerReport(reviewer, composedWorkerReportInput{AwaitNextTask: name != "review-pass-first",
		Facts: report.Facts{Summary: "Fix the missing widget case", Commit: pull.head, Verdict: "fail", FailedTasks: []string{"a"}, Body: `{"finding":"No widget case"}`}})
	label := "after-authored-failure"
	if checkGitHubReviews {
		f.reviewPassGitHubReview(listener, pull, "submitted", composedPersonReview(pull.head, "approved", 812))
		label = "after-person-approval"
	}
	after := f.workflow(label, issue.Key)
	outcome := composedReviewAttemptAt(t, after, reviewer.start.Attempt)
	if outcome.Report == nil || outcome.Report.ID != failed.ID || outcome.Report.Verdict != "fail" || outcome.Report.Commit != pull.head ||
		outcome.Decision != "fail" || outcome.PassStands || after.slot(t, composedReviewOwner).Ready || after.slot(t, composedReviewOwner).Attempt != "" {
		t.Fatalf("the authored failure did not retain its original verdict or held acceptance: %+v", outcome)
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
	if err := reviewer.input.Encode(composedWorkerReportInput{Review: &composedWorkerReviewInput{
		GitHub: f.home.github, Path: pull.path() + "/reviews", Head: pull.head, Body: body,
	}}); err != nil {
		f.t.Fatal(err)
	}
	submitted := reviewer.read(f.t).Review
	if submitted == nil || submitted.ID == 0 || submitted.CommitID != pull.head {
		f.t.Fatalf("the registered reviewer did not post the App approval at %s: %+v", pull.head, submitted)
	}
	status, answer := dispatchAnswerWith(f.t, f.home.github, http.MethodGet, pull.path()+"/reviews", nil, func(*http.Request) {})
	var reviews []githubReviewAnswer
	if status != http.StatusOK || json.Unmarshal(answer, &reviews) != nil || len(reviews) != 1 {
		f.t.Fatalf("the GitHub stand-in did not return its one posted review: HTTP %d %s", status, answer)
	}
	review := reviews[0]
	if review.ID != submitted.ID || review.CommitID != pull.head || review.User.Login != reviewAppLogin ||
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
	nodeID := fmt.Sprintf("review-%d", review.ID)
	envelope := map[string]any{
		"action": action, "pull_request": maps.Clone(pull.object), "sender": actor,
		"repository":   map[string]any{"id": 81, "full_name": composedSourceRepo, "name": "source", "default_branch": "main", "owner": map[string]string{"login": "example-org"}},
		"installation": map[string]int{"id": 1},
		"review": map[string]any{"id": review.ID, "node_id": nodeID, "state": strings.ToLower(review.State),
			"commit_id": review.CommitID, "submitted_at": review.SubmittedAt.Format(time.RFC3339Nano),
			"user": actor, "author_association": "COLLABORATOR", "body": review.Body},
	}
	f.pullObservations.Store(pull.path()+"/opinion/"+review.User.Login, map[string]any{"id": nodeID, "databaseId": review.ID,
		"state": strings.ToUpper(review.State), "submittedAt": review.SubmittedAt,
		"author": map[string]string{"login": review.User.Login}, "commit": map[string]string{"oid": review.CommitID}})
	listener.postAs("pull_request_review", delivery, envelope, statesHookTarget{kind: "integration", id: 1})
	db, err := pgx.Connect(f.t.Context(), f.board.database)
	if err != nil {
		f.t.Fatal(err)
	}
	defer db.Close(f.t.Context())
	testwait.WithinPolling(f.t, 20*time.Second, testwait.Poll, "Dispatch to store the exact GitHub review "+delivery, func() bool {
		var observed bool
		err := db.QueryRow(f.t.Context(), `select exists (
			select from pull_request_reviews where repo = $1 and number = $2 and reviewer = $3
				and review_id = $4 and state = $5 and commit_sha = $6
		) and exists (
			select from applied_deliveries where delivery_id = $7 and effect = 'merge_window'
		)`, composedSourceRepo, pull.number, strings.TrimSuffix(review.User.Login, "[bot]"),
			review.ID, strings.ToUpper(review.State), review.CommitID, delivery).Scan(&observed)
		if err != nil {
			f.t.Fatal(err)
		}
		return observed
	})
	composedCapture(f.t, delivery+".json", envelope)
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
