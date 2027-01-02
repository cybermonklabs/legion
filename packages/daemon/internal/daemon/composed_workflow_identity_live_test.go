//go:build e2e

package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const boundChildCheck = "bound-child-merge"

// TestComposedBoundChildKeepsOneIdentity binds a parent task to an existing child, runs the
// child's work through a failed review, its return and a passing replacement, lands the parent's
// protected merge that carries the child's revision, and keeps the child's required check pending
// until the child's architect records its pass. The child closes once, the parent reads that close
// through the same delegated reference, and repeating the reference and replaying its start event
// changes no identity or count.
//
//nolint:paralleltest // it sets LEGION_E2E_COMPOSED_EVIDENCE, where its scratch Dispatch and daemons write their logs.
func TestComposedBoundChildKeepsOneIdentity(t *testing.T) {
	testdb.ServerDSN(t)
	if os.Getenv("LEGION_E2E_COMPOSED_EVIDENCE") == "" {
		dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
		if dir == "" {
			dir = t.TempDir()
		}
		t.Setenv("LEGION_E2E_COMPOSED_EVIDENCE", dir)
	}
	s := newBoundChild(t)
	s.runChild()
	s.integrate()
	s.holdPending()
	s.architectPass()
	s.closeOnce()
	s.viewsAgree()
	s.repeatAndReplay()
}

type boundChild struct {
	t                        *testing.T
	f                        *composedOutside
	parent, child            scratchIssue
	listener                 *statesListener
	firstHead, correctedHead string
	pull                     composedPull
	planID                   string
	planBody                 map[string]any
	selection                boundPlan
	first, replacement       composedWorker
	reviewer, again          composedWorker
	receipts                 map[string]report.Receipt
	sessions                 map[string]string
	processes                map[string]int
	integrator, after        composedWorker
	landed                   composedFinalization
	architect                string
	result                   string
	closeEvent               string
	closeRequest             string
	census                   boundChildCensus
	bound                    string
	refusals                 []string
	launches                 map[string][]boundLaunch
}

func newBoundChild(t *testing.T) *boundChild {
	t.Helper()
	f := newComposedOutside(t, "bound-child-identity")
	s := &boundChild{t: t, f: f, receipts: map[string]report.Receipt{}, sessions: map[string]string{}, processes: map[string]int{}}
	s.parent = f.issue(f.home, "Parent whose task binds its existing child", "backlog", "")
	s.child = f.issue(f.home, "Existing child that a parent task binds", "backlog", s.parent.Key)
	s.listener = f.deliveryListener()
	childBranch := claim.IssueBranch(s.child.Key)
	s.firstHead = f.gitHome.Commit(t, childBranch, map[string]string{"child.txt": "the first work of " + s.child.Key + "\n"}, "First work of the child")
	s.correctedHead = f.gitHome.Commit(t, childBranch, map[string]string{"child.txt": "the corrected work of " + s.child.Key + "\n"}, "Corrected work of the child")
	parentBranch := claim.IssueBranch(s.parent.Key)
	status, answer := dispatchAnswerWith(t, f.home.github, http.MethodPost, "/repos/"+composedSourceRepo+"/git/refs",
		map[string]string{"ref": "refs/heads/" + parentBranch, "sha": s.correctedHead}, func(*http.Request) {})
	if status != http.StatusCreated {
		t.Fatalf("start the parent's branch on the child's corrected revision: HTTP %d %s", status, answer)
	}
	integrated := f.gitHome.Commit(t, parentBranch, map[string]string{"parent.txt": "the parent's integration of " + s.child.Key + "\n"}, "Integrate the child's work")
	s.pull = f.openDeliveryPullAt(s.listener, s.parent.Key, parentBranch, "main", integrated)

	review := composedTaskAs("review", "reviewer")
	review["attests"] = []string{"work"}
	f.ownerPlan("child-plan", s.child.Key, f.document(s.child.Key, "work", "review"), 1, composedOutsideTask("work"), review)
	verification := f.home.uploadDocument(s.child.Key, "verification.md",
		":::check{#"+boundChildCheck+" when=\"after_merge\"}\nRun the child's change on the protected merge that carries it.\n:::\n")
	f.home.approve(verification)

	integrate := composedOutsideTask("integrate", composedOutsideRef(s.child.Key, "work"), composedOutsideRef(s.child.Key, "review"))
	integrate["merges"], integrate["repository"], integrate["pull_request"] = true, composedSourceRepo, s.pull.number
	s.planID = uuid.NewString()
	s.planBody = composedPlanBody("default", "", 0,
		map[string]any{"id": "delegate", "role": "implementer", "child_issue": s.child.Key, "merges": false},
		integrate, composedOutsideTask("after", "integrate"), composedOutsideTask("wait", "delegate"))
	s.selection = boundPlanSelection(t, f.selectAs("parent-plan", composedTeam{rig: f.home}, s.parent.Key, s.planID, maps.Clone(s.planBody), http.StatusOK))

	f.home.boot()
	f.admitWithApprovedSpec(f.home, s.parent)
	f.admitPlannedChild(f.home, s.child)
	s.bound = boundSlot(t, s.view("parent-binding", s.parent.Key), "delegate").Key
	s.noParentCopy("the binding")
	return s
}

type boundPlan struct {
	ID         string `json:"id"`
	Issue      string `json:"issue"`
	Generation int    `json:"generation"`
}

func boundPlanSelection(t *testing.T, answer []byte) boundPlan {
	t.Helper()
	var plan boundPlan
	if err := json.Unmarshal(answer, &plan); err != nil || plan.ID == "" {
		t.Fatalf("UNKNOWN: the plan selection answered %s (%v)", answer, err)
	}
	return plan
}

func (s *boundChild) view(label, issue string) report.IssueWorkflowSnapshot {
	s.t.Helper()
	answer := s.f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	var view report.IssueWorkflowSnapshot
	if err := json.Unmarshal(answer, &view); err != nil || view.TaskWorkflow == nil || view.Issue != issue {
		s.t.Fatalf("UNKNOWN: the workflow read of %s named no tasks and attempts: %s (%v)", issue, answer, err)
	}
	return view
}

func boundSlot(t *testing.T, view report.IssueWorkflowSnapshot, id string) report.TaskSlot {
	t.Helper()
	for _, slot := range view.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	t.Fatalf("UNKNOWN: %s has no task %s: %+v", view.Issue, id, view.Tasks)
	return report.TaskSlot{}
}

func boundAttempt(view report.IssueWorkflowSnapshot, id string) *report.TaskAttempt {
	for i := range view.Attempts {
		if view.Attempts[i].ID == id {
			return &view.Attempts[i]
		}
	}
	return nil
}

func (s *boundChild) started(w composedWorker, receipt report.Receipt) {
	s.receipts[w.start.Attempt] = receipt
	s.sessions[w.start.Attempt] = w.start.Session
	s.processes[w.start.Attempt] = w.start.PID
}

func (s *boundChild) runChild() {
	t, f := s.t, s.f
	t.Helper()
	s.first = f.worker(f.home, s.child.Key, claim.RoleImplementer)
	f.assertStart(s.first, s.child.Key, f.workflow("child-first-work", s.child.Key).slot(t, "work"))
	s.integrateWaits("the first work")
	s.started(s.first, f.submitWorkerReport(s.first, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Produce the child's work", Commit: s.firstHead, Body: `{}`}}))
	s.reviewer = f.worker(f.home, s.child.Key, claim.RoleReviewer)
	f.assertStart(s.reviewer, s.child.Key, f.workflow("child-first-review", s.child.Key).slot(t, "review"))
	s.integrateWaits("the first review")
	failed := f.submitWorkerReport(s.reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The child's work misses a case", Commit: s.firstHead, Verdict: "fail", FailedTasks: []string{"work"}, Body: `{}`}})
	s.started(s.reviewer, failed)
	s.replacement = f.nextWorkerDelivery(s.first)
	f.assertStart(s.replacement, s.child.Key, f.workflow("child-returned-work", s.child.Key).slot(t, "work"))
	s.integrateWaits("the returned work")
	s.started(s.replacement, f.report(s.replacement, report.Facts{Summary: "Correct the returned work", Commit: s.correctedHead, Body: `{}`}))
	s.again = f.nextWorkerDelivery(s.reviewer)
	f.assertStart(s.again, s.child.Key, f.workflow("child-second-review", s.child.Key).slot(t, "review"))
	s.started(s.again, f.report(s.again, report.Facts{Summary: "The corrected work passes", Commit: s.correctedHead, Verdict: "pass", Body: `{}`}))

	child := s.view("child-attempts", s.child.Key)
	work := boundSlot(t, child, "work")
	replaced := boundAttempt(child, s.replacement.start.Attempt)
	if replaced == nil || replaced.TaskKey != work.Key || replaced.Previous != s.first.start.Attempt || !slices.Contains(replaced.Findings, failed.ID) {
		t.Fatalf("the replacement attempt %s does not return the original attempt %s of %s for the failed review %s: %+v",
			s.replacement.start.Attempt, s.first.start.Attempt, work.Key, failed.ID, replaced)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the replacement's work to pass its review", func() bool {
		a := boundAttempt(s.view("child-replacement-pass", s.child.Key), s.replacement.start.Attempt)
		return a != nil && a.PassStands
	})
	s.childAttempts("the child's work passed")
}

func (s *boundChild) noParentCopy(stage string) {
	t := s.t
	t.Helper()
	s.noBoundTake(stage)
	parent, child := s.view("parent-"+stage, s.parent.Key), s.view("child-"+stage, s.child.Key)
	delegate := boundSlot(t, parent, "delegate")
	bound := report.TaskChild{Issue: s.child.Key, Status: child.Status, Open: child.Open}
	if delegate.Key != s.bound || delegate.Child == nil || *delegate.Child != bound || delegate.Attempt != "" || delegate.DelegatedResult != nil ||
		slices.ContainsFunc(parent.Attempts, func(a report.TaskAttempt) bool { return a.TaskKey == delegate.Key }) ||
		!slices.Equal(parent.Children, []report.WorkflowChildSnapshot{{TaskChild: bound, TaskKey: delegate.Key, Labeled: child.Labeled}}) ||
		child.Parent == nil || *child.Parent != (report.WorkflowParentTask{Issue: s.parent.Key, TaskKey: delegate.Key}) {
		t.Fatalf("at %s the parent's delegated task %+v and children %+v do not name the child's own workflow (%+v, parent %+v)",
			stage, delegate, parent.Children, bound, child.Parent)
	}
}

func (s *boundChild) integrateWaits(stage string) {
	t := s.t
	t.Helper()
	s.noParentCopy(stage)
	integrate := boundSlot(t, s.view("parent-integrate-"+stage, s.parent.Key), "integrate")
	if integrate.Ready || integrate.Attempt != "" || slices.ContainsFunc(s.f.workerRuntimes[s.f.home].launchesFor(s.parent.Key), func(l composedLaunch) bool {
		return l.task == integrate.Key
	}) {
		t.Fatalf("at %s the parent's integrating task left its wait before the child's work passed its review: %+v", stage, integrate)
	}
}

func (s *boundChild) childAttempts(stage string) report.IssueWorkflowSnapshot {
	t := s.t
	t.Helper()
	child := s.view("child-identities-"+stage, s.child.Key)
	var own []report.TaskAttempt
	for _, a := range child.Attempts {
		if a.Task == "work" || a.Task == "review" || strings.HasSuffix(a.TaskKey, "#work@1") || strings.HasSuffix(a.TaskKey, "#review@1") {
			own = append(own, a)
		}
	}
	if len(own) != len(s.sessions) {
		t.Fatalf("at %s the child holds %d attempts of its tasks, want one for each of its %d actual attempts: %+v", stage, len(own), len(s.sessions), child.Attempts)
	}
	for _, a := range own {
		session, ran := s.sessions[a.ID]
		receipt := s.receipts[a.ID]
		if !ran || len(a.Launches) != 1 || a.Launches[0].Session != session || a.Report == nil || a.Report.ID != receipt.ID ||
			a.Report.Session != session || s.processes[a.ID] <= 0 {
			t.Fatalf("at %s the child's attempt %s is not the one actual attempt with its session %s, process %d and receipt %s: %+v",
				stage, a.ID, session, s.processes[a.ID], receipt.ID, a)
		}
		if a.Step == nil || a.Step.Issue != s.child.Key || a.Step.Session != session || a.Step.Agent == "" {
			t.Fatalf("at %s the child's attempt %s has step record %+v, want one of %s by its session %s", stage, a.ID, a.Step, s.child.Key, session)
		}
	}
	return child
}

func (s *boundChild) integrate() {
	t, f := s.t, s.f
	t.Helper()
	parent := s.view("parent-integrate", s.parent.Key)
	integrate := boundSlot(t, parent, "integrate")
	s.integrator = f.workerFor(f.home, s.parent.Key, claim.RoleImplementer, integrate.Key)
	parent = s.view("parent-integrate-started", s.parent.Key)
	started := boundAttempt(parent, s.integrator.start.Attempt)
	child := s.view("child-task-keys", s.child.Key)
	work, review := boundSlot(t, child, "work"), boundSlot(t, child, "review")
	want := []report.TaskDependencyResult{
		{Issue: s.child.Key, TaskKey: work.Key, Attempt: s.replacement.start.Attempt, Revision: s.correctedHead},
		{Issue: s.child.Key, TaskKey: review.Key, Attempt: s.again.start.Attempt, Revision: s.correctedHead},
	}
	if started == nil || len(started.Definition.DependencyInputs) != len(want) {
		t.Fatalf("the parent's integrating attempt %s does not name the child's reviewed work: %+v", s.integrator.start.Attempt, started)
	}
	for i, input := range started.Definition.DependencyInputs {
		input.Repository = ""
		if input != want[i] {
			t.Fatalf("the parent integrates %+v, want the child's replacement %s and its passing review %s at %s: %+v",
				started.Definition.DependencyInputs, s.replacement.start.Attempt, s.again.start.Attempt, s.correctedHead, want)
		}
	}
	if attempts := slices.DeleteFunc(slices.Clone(parent.Attempts), func(a report.TaskAttempt) bool { return a.TaskKey != integrate.Key }); len(attempts) != 1 {
		t.Fatalf("the parent's integrating task has %d attempts, want the one that started on the child's reviewed work: %+v", len(attempts), attempts)
	}
	f.report(s.integrator, report.Facts{Summary: "Integrate the child's corrected work", Commit: s.pull.head, PullRequest: s.pull.result(), Body: `{}`})
	s.landed = f.landDeliveryPull(s.listener, "parent-protected-merge", s.pull, true)
}

type boundChildCloseState struct {
	Issue          string                   `json:"issue"`
	Revision       int64                    `json:"revision"`
	State          string                   `json:"state"`
	Disposition    *string                  `json:"disposition"`
	Blockers       []boundChildCloseBlocker `json:"blockers"`
	CloseRequestID string                   `json:"close_request_id"`
	Request        *composedCloseRecord     `json:"request"`
}

type boundChildCloseBlocker struct {
	Rule string   `json:"rule"`
	Keys []string `json:"keys"`
}

func (s *boundChild) closeState() (boundChildCloseState, string) {
	s.t.Helper()
	status, body := dispatchAnswerAs(s.t, s.f.board.base, http.MethodGet, "/api/v2/issues/"+s.child.Key+"/close", nil, asPerson)
	var state boundChildCloseState
	if status != http.StatusOK || json.Unmarshal(body, &state) != nil || state.Issue != s.child.Key {
		s.t.Fatalf("UNKNOWN: the close state of %s: HTTP %d %s", s.child.Key, status, body)
	}
	return state, string(body)
}

func (s *boundChild) pending(stage string, only bool) {
	t := s.t
	t.Helper()
	state, body := s.closeState()
	if state.State != "open" {
		t.Fatalf("at %s the child %s closed while its required check %s had no pass: %s", stage, s.child.Key, boundChildCheck, body)
	}
	held := slices.ContainsFunc(state.Blockers, func(b boundChildCloseBlocker) bool {
		return b.Rule == "CLOSE_CHECK_PENDING" && slices.Equal(b.Keys, []string{boundChildCheck})
	})
	if !held || only && len(state.Blockers) != 1 {
		t.Fatalf("at %s the child's close is not held by its pending check %s alone: %s", stage, boundChildCheck, body)
	}
}

type boundChildCheckRead struct {
	BlockID string `json:"block_id"`
	When    string `json:"when"`
	Results []struct {
		ID        string       `json:"id"`
		Check     string       `json:"check_block_id"`
		Verdict   string       `json:"verdict"`
		CommitSHA string       `json:"commit_sha"`
		Role      string       `json:"role"`
		Session   string       `json:"session"`
		Actor     scratchActor `json:"actor"`
	} `json:"results"`
	ComparedWith []boundChildBasis `json:"compared_with"`
	PassStands   struct {
		Answer  string   `json:"answer"`
		Reason  string   `json:"reason"`
		Results []string `json:"results"`
		Commit  string   `json:"commit"`
	} `json:"pass_stands"`
}

type boundChildBasis struct {
	Kind        string `json:"kind"`
	Branch      string `json:"branch"`
	MergeCommit string `json:"merge_commit"`
}

func decodeBoundChildCheck(t *testing.T, stage, issue string, body []byte) boundChildCheckRead {
	t.Helper()
	var read struct {
		Issue  string                `json:"issue"`
		Checks []boundChildCheckRead `json:"checks"`
	}
	if err := json.Unmarshal(body, &read); err != nil || read.Issue != issue {
		t.Fatalf("UNKNOWN: the results of %s at %s: %s (%v)", issue, stage, body, err)
	}
	if len(read.Checks) != 1 || read.Checks[0].BlockID != boundChildCheck || read.Checks[0].When != "after_merge" {
		t.Fatalf("at %s the results of %s hold checks %+v, want its one after-merge check %s", stage, issue, read.Checks, boundChildCheck)
	}
	return read.Checks[0]
}

func (s *boundChild) checkRead(stage string) (boundChildCheckRead, string) {
	t := s.t
	t.Helper()
	status, body := dispatchAnswerAs(t, s.f.board.base, http.MethodGet, "/api/v1/issues/"+s.child.Key+"/results", nil, asPerson)
	if status != http.StatusOK {
		t.Fatalf("UNKNOWN: the results of %s at %s: HTTP %d %s", s.child.Key, stage, status, body)
	}
	return decodeBoundChildCheck(t, stage, s.child.Key, body), string(body)
}

func (s *boundChild) holdPending() {
	t, f := s.t, s.f
	t.Helper()
	var check boundChildCheckRead
	var body string
	compared := testwait.Holds(30*time.Second, testwait.Poll, func() bool {
		s.pending("the parent's protected merge", false)
		check, body = s.checkRead("the parent's protected merge")
		return slices.ContainsFunc(check.ComparedWith, func(b boundChildBasis) bool {
			return b.Kind == "branch" && b.Branch == "main" && b.MergeCommit == s.landed.Merge
		})
	})
	if !compared {
		t.Fatalf("Dispatch does not compare the child's check %s with the parent's protected merge %s that carries the child's work: %s", boundChildCheck, s.landed.Merge, body)
	}
	s.pending("the parent's protected merge", true)
	if len(check.Results) != 0 || check.PassStands.Answer != "no" || check.PassStands.Reason != "no_result" {
		t.Fatalf("at the parent's protected merge the child's check %s holds results %+v and stands %+v, want no result and no pass", boundChildCheck, check.Results, check.PassStands)
	}
	child, parent := s.view("child-pending", s.child.Key), s.view("parent-pending", s.parent.Key)
	if len(child.PullRequests) != 0 || !child.Open || child.Status == "done" || !parent.Open {
		t.Fatalf("at the parent's merge the child holds pulls %+v and is open %t (%s), the parent open %t; want no child pull and both open",
			child.PullRequests, child.Open, child.Status, parent.Open)
	}
	if !slices.ContainsFunc(parent.PullRequests, func(p report.TaskPull) bool {
		return p.Repository == composedSourceRepo && p.Number == s.pull.number && p.Merge == s.landed.Merge && p.Protected && p.State == "merged"
	}) {
		t.Fatalf("the parent does not hold its protected merge %s of pull %d: %+v", s.landed.Merge, s.pull.number, parent.PullRequests)
	}
	after := boundSlot(t, parent, "after")
	s.after = f.workerFor(f.home, s.parent.Key, claim.RoleImplementer, after.Key)
	s.pending("the parent's dependent start", true)
	if !s.view("parent-after-started", s.parent.Key).Open {
		t.Fatalf("the parent %s closed when its dependent started while the child's check was pending", s.parent.Key)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon's close request of the child to wait on its check", func() bool {
		return slices.ContainsFunc(s.closeRequests(), func(r boundChildCloseRequest) bool { return r.Code == "CLOSE_CHECK_PENDING" })
	})
	time.Sleep(time.Second)
	s.refusals = s.refusedWhilePending("the pending check")
	slot := boundSlot(t, s.view("parent-wait-pending", s.parent.Key), "wait")
	if slot.Ready || slot.Attempt != "" || len(slot.DependencyInputs) != 0 {
		t.Fatalf("the parent's waiting task left its wait before the child's verified close: %+v", slot)
	}
	s.noParentCopy("the pending check")
	s.launches = s.launchLines()
}

func boundChildHeld(r boundChildCloseRequest) bool {
	switch r.Code {
	case "CLOSE_CHECK_PENDING":
		return strings.Contains(r.Reason, boundChildCheck)
	case "CLOSE_REVISION_STALE":
		return r.Revision > r.ExpectedRevision
	}
	return false
}

func (s *boundChild) refusedWhilePending(stage string) []string {
	t := s.t
	t.Helper()
	daemon := dispatch.DaemonSession(s.f.home.cfg.Project)
	var ids []string
	for _, r := range s.closeRequests() {
		if r.Actor != daemon || r.Outcome == "closed" || !boundChildHeld(r) {
			t.Fatalf("at %s the close request %+v of %s is not the daemon's request refused by its pending check %s or by a revision that moved on", stage, r, s.child.Key, boundChildCheck)
		}
		if !slices.Contains(ids, r.RequestID) {
			ids = append(ids, r.RequestID)
		}
	}
	slices.Sort(ids)
	return ids
}

type boundLaunch struct {
	Role    claim.Role
	Claim   claim.Token
	Task    string
	Attempt string
}

func (s *boundChild) launchLines() map[string][]boundLaunch {
	lines := map[string][]boundLaunch{}
	for _, issue := range []string{s.parent.Key, s.child.Key} {
		for _, launch := range s.f.workerRuntimes[s.f.home].launchesFor(issue) {
			lines[issue] = append(lines[issue], boundLaunch{Role: launch.spec.Role, Claim: launch.spec.Claim, Task: launch.task, Attempt: launch.attempt})
		}
		slices.SortFunc(lines[issue], func(a, b boundLaunch) int {
			return cmp.Or(cmp.Compare(a.Task, b.Task), cmp.Compare(a.Attempt, b.Attempt), cmp.Compare(a.Role, b.Role), cmp.Compare(a.Claim, b.Claim))
		})
	}
	return lines
}

type boundChildCloseRequest struct {
	RequestID        string
	ExpectedRevision int64
	Actor            string
	Outcome          string
	Code             string
	Reason           string
	Revision         int64
}

func (s *boundChild) closeRequests() []boundChildCloseRequest {
	t := s.t
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, s.f.board.database)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	rows, err := pool.Query(ctx, `select request_id::text, expected_revision, coalesce(actor->>'id', ''), outcome, coalesce(code, ''), reason, revision
		from issue_close_requests where issue_key = $1 order by answered_at, request_id`, s.child.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var requests []boundChildCloseRequest
	for rows.Next() {
		var r boundChildCloseRequest
		if err := rows.Scan(&r.RequestID, &r.ExpectedRevision, &r.Actor, &r.Outcome, &r.Code, &r.Reason, &r.Revision); err != nil {
			t.Fatal(err)
		}
		requests = append(requests, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return requests
}

func (s *boundChild) distinctCloses(stage string) []string {
	t := s.t
	t.Helper()
	daemon := dispatch.DaemonSession(s.f.home.cfg.Project)
	byRevision := map[int64][]string{}
	for _, r := range s.closeRequests() {
		if r.Actor != daemon {
			t.Fatalf("at %s Dispatch recorded a close request of %s by %s, want only the daemon %s", stage, s.child.Key, r.Actor, daemon)
		}
		if !slices.Contains(byRevision[r.ExpectedRevision], r.RequestID) {
			byRevision[r.ExpectedRevision] = append(byRevision[r.ExpectedRevision], r.RequestID)
		}
	}
	var lines []string
	for revision, ids := range byRevision {
		if len(ids) != 1 {
			t.Fatalf("at %s Dispatch recorded %d different close requests of %s at revision %d: %v; want one obligation per revision", stage, len(ids), s.child.Key, revision, ids)
		}
		lines = append(lines, fmt.Sprintf("%d %s", revision, ids[0]))
	}
	slices.Sort(lines)
	return lines
}

func (s *boundChild) architectPass() {
	t, f := s.t, s.f
	t.Helper()
	var architects []composedLaunch
	for _, launch := range f.workerRuntimes[f.home].launchesFor(s.child.Key) {
		if launch.spec.Role == claim.RoleArchitect {
			architects = append(architects, launch)
		}
	}
	if len(architects) != 1 {
		t.Fatalf("the child has %d architect launches, want its one architect: %+v", len(architects), architects)
	}
	session, _ := registerLaunch(t, f.home.d, architects[0].spec)
	s.architect = session
	shell := cliShell{t: t, dir: t.TempDir(), session: session, base: f.board.base, token: f.board.token}
	out, code := runStepRecordsCLI(shell, liveCLICheckout(t), "result", "--issue", s.child.Key, "--check", boundChildCheck,
		"--verdict", "pass", "--commit", s.landed.Merge, "--surface", "cli", "--run", "run the child's change on the parent's merge",
		"--observed", "The child's change passed on the parent's protected merge.",
		"--negative-control", "The merge without the child's corrected revision fails the check.")
	if code != 0 {
		t.Fatalf("the child's architect %s could not record its pass of %s at %s: exit %d: %s", session, boundChildCheck, s.landed.Merge, code, out)
	}
	var recorded []scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, s.child.Key) {
		if event.Type == "result.recorded" {
			recorded = append(recorded, event)
		}
	}
	if len(recorded) != 1 {
		t.Fatalf("the child holds %d recorded results, want the architect's one pass", len(recorded))
	}
	var payload struct {
		ResultID  string `json:"result_id"`
		Check     string `json:"check_block_id"`
		Verdict   string `json:"verdict"`
		CommitSHA string `json:"commit_sha"`
	}
	if err := json.Unmarshal(recorded[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	if recorded[0].Actor != (scratchActor{Kind: "session", ID: session}) || payload.Check != boundChildCheck || payload.Verdict != "pass" ||
		payload.CommitSHA != s.landed.Merge || payload.ResultID == "" {
		t.Fatalf("the recorded pass %+v by %+v is not the child architect %s's pass of %s at the parent's merge %s",
			payload, recorded[0].Actor, session, boundChildCheck, s.landed.Merge)
	}
	s.result = payload.ResultID
	check, body := s.checkRead("the architect's pass")
	if len(check.Results) != 1 || check.Results[0].ID != s.result || check.Results[0].Check != boundChildCheck || check.Results[0].Verdict != "pass" ||
		check.Results[0].Role != "architect" || check.Results[0].CommitSHA != s.landed.Merge || check.Results[0].Session != session || check.Results[0].Actor != recorded[0].Actor ||
		check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{s.result}) {
		t.Fatalf("the child's results do not hold the architect's one standing pass %s of %s at %s: %s", s.result, boundChildCheck, s.landed.Merge, body)
	}
}

func (s *boundChild) closeOnce() {
	t, f := s.t, s.f
	t.Helper()
	var state boundChildCloseState
	var body string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the child's verified close after its required pass", func() bool {
		state, body = s.closeState()
		return state.State == "closed"
	})
	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	if state.Disposition == nil || *state.Disposition != "verified" || state.CloseRequestID == "" || state.Request == nil || state.Request.Actor != daemon {
		t.Fatalf("the child did not close verified by the daemon's request: %s", body)
	}
	s.closeRequest = state.CloseRequestID
	s.closeEvent = f.verifiedCloseEvent(s.child.Key, s.closeRequest, daemon)
	wait := boundSlot(t, s.view("parent-wait-key", s.parent.Key), "wait")
	waiter := f.workerFor(f.home, s.parent.Key, claim.RoleImplementer, wait.Key)
	s.noBoundTake("the child's close")
	parent, child := s.view("parent-closed", s.parent.Key), s.view("child-closed", s.child.Key)
	delegate := boundSlot(t, parent, "delegate")
	want := report.TaskDependencyResult{Issue: s.child.Key, Evidence: s.closeEvent}
	bound := report.TaskChild{Issue: s.child.Key, Status: child.Status, Open: child.Open}
	if child.Open || delegate.Key != s.bound || delegate.Child == nil || *delegate.Child != bound || delegate.Attempt != "" ||
		delegate.DelegatedResult == nil || *delegate.DelegatedResult != want ||
		!slices.Equal(parent.Children, []report.WorkflowChildSnapshot{{TaskChild: bound, TaskKey: delegate.Key, Labeled: child.Labeled}}) ||
		child.Parent == nil || *child.Parent != (report.WorkflowParentTask{Issue: s.parent.Key, TaskKey: delegate.Key}) {
		t.Fatalf("after the child's close the parent's delegated task %+v and children %+v do not name the child's close %s (%+v, parent %+v)",
			delegate, parent.Children, s.closeEvent, bound, child.Parent)
	}
	started := boundAttempt(parent, waiter.start.Attempt)
	if started == nil || !slices.Equal(started.Definition.DependencyInputs, []report.TaskDependencyResult{want}) {
		t.Fatalf("the parent's waiting task started on %+v, want the child's verified close %+v", started, want)
	}
	closed := 0
	for _, r := range s.closeRequests() {
		if r.Outcome == "closed" {
			closed++
		}
	}
	if closed != 1 {
		t.Fatalf("Dispatch recorded %d close requests of %s that closed it, want one: %+v", closed, s.child.Key, s.closeRequests())
	}
	s.obligations(waiter)
	s.census = s.count("the child's close")
}

func (s *boundChild) obligations(waiter composedWorker) {
	t := s.t
	t.Helper()
	check, body := s.checkRead("the obligations of the pass")
	if !slices.ContainsFunc(check.ComparedWith, func(b boundChildBasis) bool {
		return b.Kind == "branch" && b.Branch == "main" && b.MergeCommit == s.landed.Merge
	}) || len(check.Results) != 1 || check.Results[0].ID != s.result || check.PassStands.Answer != "yes" || !slices.Equal(check.PassStands.Results, []string{s.result}) {
		t.Fatalf("after the pass the child's check %s does not hold the one delivery %s and the one pass %s: %s", boundChildCheck, s.landed.Merge, s.result, body)
	}
	daemon := dispatch.DaemonSession(s.f.home.cfg.Project)
	requests := s.closeRequests()
	closing := slices.IndexFunc(requests, func(r boundChildCloseRequest) bool { return r.RequestID == s.closeRequest })
	if closing < 0 || requests[closing].Outcome != "closed" {
		t.Fatalf("after the pass Dispatch holds no closed request %s of %s: %+v", s.closeRequest, s.child.Key, requests)
	}
	for _, r := range requests {
		switch {
		case r.Actor != daemon:
			t.Fatalf("after the pass Dispatch holds a close request of %s by %s, want only the daemon %s: %+v", s.child.Key, r.Actor, daemon, r)
		case r.Outcome == "closed" || r.Outcome == "already_closed":
			if r.ExpectedRevision != requests[closing].ExpectedRevision {
				t.Fatalf("the close request %+v of %s is answered by another close than %s at revision %d", r, s.child.Key, s.closeRequest, requests[closing].ExpectedRevision)
			}
		case boundChildHeld(r) && r.ExpectedRevision < requests[closing].ExpectedRevision:
		default:
			t.Fatalf("the close request %+v of %s is answered neither by its pending check %s nor by the close after the pass %s", r, s.child.Key, boundChildCheck, s.result)
		}
	}
	for _, id := range s.refusals {
		if !slices.ContainsFunc(requests, func(r boundChildCloseRequest) bool { return r.RequestID == id }) {
			t.Fatalf("the close request %s refused at the pending check of %s left Dispatch's record after the pass: %+v", id, s.child.Key, requests)
		}
	}
	now := s.launchLines()
	if !slices.Equal(now[s.child.Key], s.launches[s.child.Key]) {
		t.Fatalf("between the pending check and the close the runtime started %+v for the child, want its launches %+v unchanged", now[s.child.Key], s.launches[s.child.Key])
	}
	added := slices.Clone(now[s.parent.Key])
	for _, launch := range s.launches[s.parent.Key] {
		i := slices.Index(added, launch)
		if i < 0 {
			t.Fatalf("the parent's launch %+v left the runtime's record after the pass: %+v", launch, now[s.parent.Key])
		}
		added = slices.Delete(added, i, i+1)
	}
	waited := boundLaunch{Role: claim.RoleImplementer, Claim: waiter.start.Claim, Task: boundSlot(t, s.view("parent-obligations", s.parent.Key), "wait").Key, Attempt: waiter.start.Attempt}
	if !slices.Contains(added, waited) {
		t.Fatalf("between the pending check and the close the runtime started %+v for the parent, want its waiting task %+v among them", added, waited)
	}
	for _, launch := range added {
		starts := 0
		for _, other := range now[s.parent.Key] {
			if other.Task == launch.Task {
				starts++
			}
		}
		if launch.Task == "" || launch.Task == s.bound || starts != 1 {
			t.Fatalf("between the pending check and the close the runtime started %+v for the parent again or outside a task of its own, want one start per task beside %+v", launch, s.launches[s.parent.Key])
		}
	}
	s.distinctCloses("the architect's pass")
}

func (s *boundChild) noBoundTake(stage string) {
	t := s.t
	t.Helper()
	delegate := boundSlot(t, s.view("parent-delegate-key", s.parent.Key), "delegate")
	var asked []string
	granted := false
	for _, r := range s.f.proxy.landedSince(0) {
		if r.Method == http.MethodPost && strings.Contains(r.Route, "/api/v2/issues/"+s.parent.Key+"/tasks/") && strings.HasSuffix(r.Route, "/take") &&
			(strings.Contains(r.Route, delegate.Key) || strings.Contains(r.Route, strings.ReplaceAll(delegate.Key, "/", "%2F"))) {
			asked = append(asked, fmt.Sprintf("%s %s %d", r.Method, r.Route, r.Status))
			granted = granted || r.Status == http.StatusOK
		}
	}
	executions := func() []string {
		var started []string
		for _, launch := range s.f.workerRuntimes[s.f.home].launchesFor(s.parent.Key) {
			if launch.task == delegate.Key {
				started = append(started, fmt.Sprintf("%s %s %s", launch.spec.Claim, launch.task, launch.attempt))
			}
		}
		return started
	}
	if granted {
		testwait.Holds(30*time.Second, testwait.Poll, func() bool { return len(executions()) != 0 })
	}
	if started := executions(); len(started) != 0 {
		t.Fatalf("at %s the runtime started %v for the task bound to %s; want its work run only as the child's own attempts", stage, started, s.child.Key)
	}
	if len(asked) != 0 {
		t.Fatalf("at %s the parent daemon asked for the task bound to %s: %v; want no take of %s", stage, s.child.Key, asked, delegate.Key)
	}
}

type boundChildCensus struct {
	ChildAttempts, ParentAttempts []string
	Delegate, Children, Parent    string
	ChildPulls, ParentPulls       []string
	Checks, Results               []string
	Launches, Closes              []string
}

func (s *boundChild) count(stage string) boundChildCensus {
	t, f := s.t, s.f
	t.Helper()
	time.Sleep(2 * time.Second)
	s.noBoundTake(stage)
	var c boundChildCensus
	parent, child := s.view("census-parent", s.parent.Key), s.view("census-child", s.child.Key)
	for _, a := range child.Attempts {
		c.ChildAttempts = append(c.ChildAttempts, boundAttemptLine(a))
	}
	for _, a := range parent.Attempts {
		c.ParentAttempts = append(c.ParentAttempts, boundAttemptLine(a))
	}
	delegate := boundSlot(t, parent, "delegate")
	c.Delegate = fmt.Sprintf("%s %+v %+v %s", delegate.Key, delegate.Child, delegate.DelegatedResult, delegate.Attempt)
	c.Children = fmt.Sprintf("%+v", parent.Children)
	c.Parent = fmt.Sprintf("%+v", child.Parent)
	for _, p := range child.PullRequests {
		c.ChildPulls = append(c.ChildPulls, fmt.Sprintf("%s#%d %s %s %t", p.Repository, p.Number, p.State, p.Merge, p.Protected))
	}
	for _, p := range parent.PullRequests {
		c.ParentPulls = append(c.ParentPulls, fmt.Sprintf("%s#%d %s %s %t", p.Repository, p.Number, p.State, p.Merge, p.Protected))
	}
	for _, set := range child.Checks {
		for _, check := range set.Checks {
			c.Checks = append(c.Checks, fmt.Sprintf("%s %s %t %s %s", set.Repository, set.Head, set.Current, check.ID, check.State))
		}
	}
	check, _ := s.checkRead(stage)
	c.Results = boundResultLines(check)
	for _, issue := range []string{s.parent.Key, s.child.Key} {
		for _, launch := range f.workerRuntimes[f.home].launchesFor(issue) {
			c.Launches = append(c.Launches, fmt.Sprintf("%s %s %s %s %s", issue, launch.spec.Role, launch.spec.Claim, launch.task, launch.attempt))
		}
	}
	c.Closes = s.distinctCloses(stage)
	for _, lines := range [][]string{c.ChildAttempts, c.ParentAttempts, c.ChildPulls, c.ParentPulls, c.Checks, c.Launches} {
		slices.Sort(lines)
	}
	return c
}

func boundAttemptLine(a report.TaskAttempt) string {
	var launches []string
	for _, l := range a.Launches {
		launches = append(launches, fmt.Sprintf("%d:%s", l.Number, l.Session))
	}
	receipt := ""
	if a.Report != nil {
		receipt = a.Report.ID + ":" + a.Report.Session
	}
	step := ""
	if a.Step != nil {
		step = fmt.Sprintf("%s:%s:%d:%s:%s", a.Step.ID, a.Step.Issue, a.Step.Attempt, a.Step.Session, a.Step.Result)
	}
	return fmt.Sprintf("%s %s prev=%s launches=%v report=%s step=%s inputs=%+v", a.ID, a.TaskKey, a.Previous, launches, receipt, step, a.Definition.DependencyInputs)
}

func boundAttemptLines(view report.IssueWorkflowSnapshot) []string {
	var lines []string
	for _, a := range view.Attempts {
		lines = append(lines, boundAttemptLine(a))
	}
	slices.Sort(lines)
	return lines
}

func boundResultLines(check boundChildCheckRead) []string {
	lines := []string{fmt.Sprintf("%s stands %s %v", check.BlockID, check.PassStands.Answer, check.PassStands.Results)}
	for _, r := range check.Results {
		lines = append(lines, fmt.Sprintf("%s %s %s %s %s %s %+v", r.Check, r.ID, r.Verdict, r.CommitSHA, r.Role, r.Session, r.Actor))
	}
	slices.Sort(lines[1:])
	return lines
}

func (s *boundChild) viewsAgree() {
	t, f := s.t, s.f
	t.Helper()
	child := s.childAttempts("the child's close")
	parent := s.view("parent-views", s.parent.Key)
	for _, a := range parent.Attempts {
		if _, own := s.sessions[a.ID]; own || a.Step != nil && a.Step.Issue == s.child.Key {
			t.Fatalf("the parent's workflow holds a copy of the child's attempt %s: %+v", a.ID, a)
		}
	}
	token := f.home.mintPersonalToken("bound-child-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: "ses_bound_child_reader", base: f.board.base, token: token}
	root := liveCLICheckout(t)
	cli := func(args ...string) string {
		t.Helper()
		out, code := runStepRecordsCLI(shell, root, args...)
		if code != 0 {
			t.Fatalf("dispatch %s as a person exited %d: %s", strings.Join(args, " "), code, out)
		}
		return out
	}
	for _, view := range []report.IssueWorkflowSnapshot{parent, child} {
		out := cli("api", "--path", "/api/v2/issues/"+view.Issue+"/workflow")
		var read report.IssueWorkflowSnapshot
		if err := json.Unmarshal([]byte(out), &read); err != nil || read.TaskWorkflow == nil || read.Issue != view.Issue {
			t.Fatalf("UNKNOWN: dispatch api read no workflow of %s: %v\n%s", view.Issue, err, out)
		}
		if got, want := boundAttemptLines(read), boundAttemptLines(view); !slices.Equal(got, want) {
			t.Fatalf("the CLI shows the attempts of %s as %v, the API as %v", view.Issue, got, want)
		}
		if fmt.Sprintf("%+v %+v", read.Children, read.Parent) != fmt.Sprintf("%+v %+v", view.Children, view.Parent) {
			t.Fatalf("the CLI shows %s with children %+v and parent %+v, the API with %+v and %+v", view.Issue, read.Children, read.Parent, view.Children, view.Parent)
		}
	}
	var steps stepRecordsRead
	status, body := dispatchAnswerAs(t, f.board.base, http.MethodGet, "/api/v1/issues/"+s.child.Key+"/steps", nil, asPerson)
	if status != http.StatusOK || json.Unmarshal(body, &steps) != nil {
		t.Fatalf("UNKNOWN: the step records of %s: HTTP %d %s", s.child.Key, status, body)
	}
	records := map[string]stepRecordRead{}
	var api []string
	for _, task := range steps.Tasks {
		for _, r := range task.Steps {
			records[r.ID] = r
			api = append(api, fmt.Sprintf("%s %d %s %s %d %s %s", r.Task, r.Step, r.Kind, r.Role, r.Attempt, r.Agent, r.Result))
		}
	}
	for _, a := range child.Attempts {
		session, own := s.sessions[a.ID]
		if !own {
			continue
		}
		if r, held := records[a.Step.ID]; !held || r.Session != session || r.Attempt != a.Step.Attempt || r.Result != a.Step.Result {
			t.Fatalf("the step records of %s hold %+v for attempt %s, whose workflow names step %+v by session %s", s.child.Key, r, a.ID, a.Step, session)
		}
	}
	out := cli("steps", "--issue", s.child.Key)
	printed, err := parseSteps(s.child.Key, out)
	if err != nil {
		t.Fatalf("UNKNOWN: dispatch steps --issue %s: %v\n%s", s.child.Key, err, out)
	}
	var shown []string
	for _, l := range printed.lines {
		shown = append(shown, fmt.Sprintf("%s %d %s %s %d %s %s", l.task, l.step, l.kind, l.role, l.attempt, l.agent, l.result))
	}
	slices.Sort(api)
	slices.Sort(shown)
	if !slices.Equal(api, shown) {
		t.Fatalf("dispatch steps --issue %s shows %v, the step records read %v", s.child.Key, shown, api)
	}
	check, _ := s.checkRead("the two views")
	read := decodeBoundChildCheck(t, "the CLI view", s.child.Key, []byte(cli("api", "--path", "/api/v1/issues/"+s.child.Key+"/results")))
	if got, want := boundResultLines(read), boundResultLines(check); !slices.Equal(got, want) || !slices.Equal(want, s.census.Results) {
		t.Fatalf("the CLI shows the child's results as %v, the API as %v, and the census at the close counted %v", got, want, s.census.Results)
	}
}

func (s *boundChild) repeatAndReplay() {
	t, f := s.t, s.f
	t.Helper()
	again := boundPlanSelection(t, f.selectAs("parent-plan-repeat", composedTeam{rig: f.home}, s.parent.Key, s.planID, maps.Clone(s.planBody), http.StatusOK))
	if again != s.selection {
		t.Fatalf("repeating the parent's reference to %s answered plan %+v, want the selected plan %+v", s.child.Key, again, s.selection)
	}
	s.same("the repeated parent reference")
	daemon := scratchActor{Kind: "session", ID: dispatch.DaemonSession(f.home.cfg.Project)}
	var starts []scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, s.parent.Key) {
		var status struct {
			To    string `json:"to"`
			Child string `json:"child_key"`
		}
		if event.Type == "child.status" && event.Actor == daemon && json.Unmarshal(event.Payload, &status) == nil && status.To == "in_progress" && status.Child == s.child.Key {
			starts = append(starts, event)
		}
	}
	if len(starts) != 1 {
		t.Fatalf("UNKNOWN: the parent holds %d start events of the child by %s, want one: %+v", len(starts), daemon.ID, starts)
	}
	s.replay(s.parent.Key, starts[0])
	s.same("the replayed start event")
}

func (s *boundChild) same(stage string) {
	t := s.t
	t.Helper()
	now := s.count(stage)
	for _, pair := range [][2]any{
		{now.ChildAttempts, s.census.ChildAttempts}, {now.ParentAttempts, s.census.ParentAttempts},
		{now.ChildPulls, s.census.ChildPulls}, {now.ParentPulls, s.census.ParentPulls}, {now.Checks, s.census.Checks},
		{now.Results, s.census.Results}, {now.Launches, s.census.Launches}, {now.Closes, s.census.Closes},
		{now.Delegate, s.census.Delegate}, {now.Children, s.census.Children}, {now.Parent, s.census.Parent},
	} {
		if fmt.Sprint(pair[0]) != fmt.Sprint(pair[1]) {
			t.Fatalf("after %s the identities changed: now %v, at the child's close %v", stage, pair[0], pair[1])
		}
	}
}

func (s *boundChild) replay(issue string, event scratchEvent) {
	t, f := s.t, s.f
	t.Helper()
	ctx := testwait.Context(t)
	js, err := jetstream.New(testnats.Connect(t, f.board.natsURL))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + f.home.cfg.Project + "." + issue + "." + event.Type
	reader, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{FilterSubjects: []string{subject}, DeliverPolicy: jetstream.DeliverAllPolicy})
	if err != nil {
		t.Fatal(err)
	}
	var data []byte
	for data == nil {
		msg, err := reader.Next(jetstream.FetchMaxWait(5 * time.Second))
		if err != nil {
			t.Fatalf("UNKNOWN: no stored message of event %d on %s: %v", event.ID, subject, err)
		}
		var envelope struct {
			Payload string `json:"payload"`
		}
		var published scratchEvent
		if json.Unmarshal(msg.Data(), &envelope) == nil && json.Unmarshal([]byte(envelope.Payload), &published) == nil && published.ID == event.ID {
			data = msg.Data()
		}
	}
	again, err := js.Publish(ctx, subject, data)
	if err != nil || again.Duplicate {
		t.Fatalf("publish event %d again on %s: %+v, %v", event.ID, subject, again, err)
	}
	consumer, err := js.Consumer(ctx, "ENVOY_NOTIFICATIONS", "legion-go-"+f.home.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon to acknowledge the replayed event", func() bool {
		info, err := consumer.Info(ctx)
		return err == nil && info.AckFloor.Stream >= again.Sequence
	})
}
