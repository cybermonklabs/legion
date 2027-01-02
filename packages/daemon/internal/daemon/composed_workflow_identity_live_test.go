//go:build e2e

package daemon

import (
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
	started := time.Now()
	s := newBoundChild(t)
	s.runChild()
	t.Logf("TIMING child after %s", time.Since(started))
	s.integrate()
	t.Logf("TIMING integrate after %s", time.Since(started))
	s.holdPending()
	t.Logf("TIMING pending after %s", time.Since(started))
	s.architectPass()
	t.Logf("TIMING pass after %s", time.Since(started))
	s.closeOnce()
	t.Logf("TIMING closed after %s", time.Since(started))
	s.viewsAgree()
	s.repeatAndReplay()
	t.Logf("TIMING end after %s", time.Since(started))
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
	proxyMark                int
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

	integrate := composedOutsideTask("integrate", composedOutsideRef(s.child.Key, "work"))
	integrate["merges"], integrate["repository"], integrate["pull_request"] = true, composedSourceRepo, s.pull.number
	s.planID = uuid.NewString()
	s.planBody = composedPlanBody("default", "", 0,
		map[string]any{"id": "delegate", "role": "implementer", "child_issue": s.child.Key, "merges": false},
		integrate, composedOutsideTask("after", "integrate"), composedOutsideTask("wait", "delegate"))
	f.selectAs("parent-plan", composedTeam{rig: f.home}, s.parent.Key, s.planID, maps.Clone(s.planBody), http.StatusOK)

	f.home.boot()
	f.admitWithApprovedSpec(f.home, s.parent)
	f.admitPlannedChild(f.home, s.child)
	return s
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
	s.noParentCopy("the first work")
	s.started(s.first, f.submitWorkerReport(s.first, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "Produce the child's work", Commit: s.firstHead, Body: `{}`}}))
	s.reviewer = f.worker(f.home, s.child.Key, claim.RoleReviewer)
	f.assertStart(s.reviewer, s.child.Key, f.workflow("child-first-review", s.child.Key).slot(t, "review"))
	failed := f.submitWorkerReport(s.reviewer, composedWorkerReportInput{AwaitNextTask: true,
		Facts: report.Facts{Summary: "The child's work misses a case", Commit: s.firstHead, Verdict: "fail", FailedTasks: []string{"work"}, Body: `{}`}})
	s.started(s.reviewer, failed)
	s.replacement = f.nextWorkerDelivery(s.first)
	f.assertStart(s.replacement, s.child.Key, f.workflow("child-returned-work", s.child.Key).slot(t, "work"))
	s.noParentCopy("the returned work")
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
	parent, child := s.view("parent-"+stage, s.parent.Key), s.view("child-"+stage, s.child.Key)
	delegate := boundSlot(t, parent, "delegate")
	bound := report.TaskChild{Issue: s.child.Key, Status: child.Status, Open: child.Open}
	if delegate.Child == nil || *delegate.Child != bound || delegate.Attempt != "" || delegate.DelegatedResult != nil ||
		slices.ContainsFunc(parent.Attempts, func(a report.TaskAttempt) bool { return a.TaskKey == delegate.Key }) ||
		!slices.Equal(parent.Children, []report.WorkflowChildSnapshot{{TaskChild: bound, TaskKey: delegate.Key, Labeled: child.Labeled}}) ||
		child.Parent == nil || *child.Parent != (report.WorkflowParentTask{Issue: s.parent.Key, TaskKey: delegate.Key}) {
		t.Fatalf("at %s the parent's delegated task %+v and children %+v do not name the child's own workflow (%+v, parent %+v)",
			stage, delegate, parent.Children, bound, child.Parent)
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
		if a.Step == nil || a.Step.Issue != s.child.Key || a.Step.Session != session {
			t.Logf("DIAG at %s attempt %s step %+v", stage, a.ID, a.Step)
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
	work := boundSlot(t, s.view("child-work-key", s.child.Key), "work")
	if started == nil || len(started.Definition.DependencyInputs) != 1 {
		t.Fatalf("the parent's integrating attempt %s names no one input: %+v", s.integrator.start.Attempt, started)
	}
	input := started.Definition.DependencyInputs[0]
	if input.Issue != s.child.Key || input.TaskKey != work.Key || input.Attempt != s.replacement.start.Attempt || input.Revision != s.correctedHead {
		t.Fatalf("the parent integrates %+v, want the child's replacement attempt %s of %s at %s",
			input, s.replacement.start.Attempt, work.Key, s.correctedHead)
	}
	t.Logf("DIAG integrate input %+v", input)
	f.report(s.integrator, report.Facts{Summary: "Integrate the child's corrected work", Commit: s.pull.head, PullRequest: s.pull.result(), Body: `{}`})
	s.landed = f.landDeliveryPull(s.listener, "parent-protected-merge", s.pull, true)
}

type boundChildCloseCheck struct {
	Check       string `json:"check"`
	Repository  string `json:"repository"`
	PullRequest int    `json:"pull_request"`
	MergeCommit string `json:"merge_commit"`
	ResultID    string `json:"result_id"`
}

type boundChildCloseState struct {
	Issue       string  `json:"issue"`
	Revision    int64   `json:"revision"`
	State       string  `json:"state"`
	Disposition *string `json:"disposition"`
	Blockers    []struct {
		Rule   string                 `json:"rule"`
		Keys   []string               `json:"keys"`
		Checks []boundChildCloseCheck `json:"checks"`
	} `json:"blockers"`
	Request *composedCloseRecord `json:"request"`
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

func (s *boundChild) holdPending() {
	t, f := s.t, s.f
	t.Helper()
	var state boundChildCloseState
	var body string
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the child's close to wait on its check at the parent's merge", func() bool {
		state, body = s.closeState()
		return state.State != "open" || len(state.Blockers) > 0 && slices.ContainsFunc(state.Blockers[0].Checks, func(c boundChildCloseCheck) bool {
			return c.MergeCommit == s.landed.Merge
		})
	})
	t.Logf("DIAG pending state %s", body)
	if state.State != "open" {
		t.Fatalf("the child %s closed while its required check %s had no pass at the parent's merge %s: %s", s.child.Key, boundChildCheck, s.landed.Merge, body)
	}
	if len(state.Blockers) != 1 || state.Blockers[0].Rule != "CLOSE_CHECK_PENDING" || !slices.Equal(state.Blockers[0].Keys, []string{boundChildCheck}) ||
		len(state.Blockers[0].Checks) != 1 || state.Blockers[0].Checks[0].Check != boundChildCheck ||
		state.Blockers[0].Checks[0].Repository != composedSourceRepo || state.Blockers[0].Checks[0].PullRequest != s.pull.number ||
		state.Blockers[0].Checks[0].MergeCommit != s.landed.Merge || state.Blockers[0].Checks[0].ResultID != "" {
		t.Fatalf("the child's close does not wait only on %s at the parent's protected merge %s of pull %d: %s", boundChildCheck, s.landed.Merge, s.pull.number, body)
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
	if state, body = s.closeState(); state.State != "open" || s.view("parent-after-started", s.parent.Key).Open != true {
		t.Fatalf("the parent's dependent started after the child or parent closed: %s", body)
	}
	testwait.WithinPolling(t, 30*time.Second, testwait.Poll, "the daemon's close request of the child at its current revision", func() bool {
		current, _ := s.closeState()
		return slices.ContainsFunc(s.closeRequests(), func(r boundChildCloseRequest) bool { return r.ExpectedRevision == current.Revision })
	})
	time.Sleep(time.Second)
	for _, r := range s.closeRequests() {
		t.Logf("DIAG pending close request %+v", r)
	}
	s.distinctCloses("the pending check")
	for _, r := range s.closeRequests() {
		if r.Outcome == "closed" {
			t.Fatalf("a close request of %s closed it while %s was pending: %+v", s.child.Key, boundChildCheck, r)
		}
	}
	slot := boundSlot(t, s.view("parent-wait-pending", s.parent.Key), "wait")
	if slot.Ready || slot.Attempt != "" || len(slot.DependencyInputs) != 0 {
		t.Fatalf("the parent's waiting task left its wait before the child's verified close: %+v", slot)
	}
}

type boundChildCloseRequest struct {
	RequestID        string
	ExpectedRevision int64
	Actor            string
	Outcome          string
	Code             string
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
	rows, err := pool.Query(ctx, `select request_id::text, expected_revision, coalesce(actor->>'id', ''), outcome, coalesce(code, '')
		from issue_close_requests where issue_key = $1 order by answered_at, request_id`, s.child.Key)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var requests []boundChildCloseRequest
	for rows.Next() {
		var r boundChildCloseRequest
		if err := rows.Scan(&r.RequestID, &r.ExpectedRevision, &r.Actor, &r.Outcome, &r.Code); err != nil {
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
	for _, event := range scratchEventsOf(t, f.board.base, s.child.Key) {
		if event.Type == "issue.role_holders_changed" {
			t.Logf("DIAG role holders %s", event.Payload)
		}
	}
	shell := cliShell{t: t, dir: t.TempDir(), session: session, base: f.board.base, token: f.board.token}
	shell.recordTesterCheck(liveCLICheckout(t), s.child.Key, boundChildCheck, s.landed.Merge, "pass")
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
		Role      string `json:"role"`
		CommitSHA string `json:"commit_sha"`
	}
	if err := json.Unmarshal(recorded[0].Payload, &payload); err != nil {
		t.Fatal(err)
	}
	t.Logf("DIAG result event %+v actor %+v", payload, recorded[0].Actor)
	if recorded[0].Actor != (scratchActor{Kind: "session", ID: session}) || payload.Check != boundChildCheck || payload.Verdict != "pass" ||
		payload.CommitSHA != s.landed.Merge || payload.ResultID == "" {
		t.Fatalf("the recorded pass %+v by %+v is not the child architect %s's pass of %s at the parent's merge %s",
			payload, recorded[0].Actor, session, boundChildCheck, s.landed.Merge)
	}
	s.result = payload.ResultID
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
	if state.Disposition == nil || *state.Disposition != "verified" || state.Request == nil || state.Request.Outcome != "closed" ||
		state.Request.Actor != daemon || state.Request.RequestID == "" {
		t.Fatalf("the child did not close verified by the daemon's request: %s", body)
	}
	s.closeRequest = state.Request.RequestID
	s.closeEvent = f.verifiedCloseEvent(s.child.Key, s.closeRequest, daemon)
	wait := boundSlot(t, s.view("parent-wait-key", s.parent.Key), "wait")
	waiter := f.workerFor(f.home, s.parent.Key, claim.RoleImplementer, wait.Key)
	s.noBoundTake("the child's close")
	parent, child := s.view("parent-closed", s.parent.Key), s.view("child-closed", s.child.Key)
	delegate := boundSlot(t, parent, "delegate")
	want := report.TaskDependencyResult{Issue: s.child.Key, Evidence: s.closeEvent}
	bound := report.TaskChild{Issue: s.child.Key, Status: child.Status, Open: child.Open}
	if child.Open || delegate.Child == nil || *delegate.Child != bound || delegate.Attempt != "" ||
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
	s.census = s.count("the child's close")
}

func (s *boundChild) noBoundTake(stage string) {
	t := s.t
	t.Helper()
	time.Sleep(2 * time.Second)
	delegate := boundSlot(t, s.view("parent-delegate-key", s.parent.Key), "delegate")
	var asked []string
	for _, r := range s.f.proxy.landedSince(0) {
		if r.Method == http.MethodPost && strings.Contains(r.Route, "/api/v2/issues/"+s.parent.Key+"/tasks/") && strings.HasSuffix(r.Route, "/take") &&
			(strings.Contains(r.Route, delegate.Key) || strings.Contains(r.Route, strings.ReplaceAll(delegate.Key, "/", "%2F"))) {
			asked = append(asked, fmt.Sprintf("%s %s %d", r.Method, r.Route, r.Status))
		}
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
	c.Results = s.results(stage)
	for _, issue := range []string{s.parent.Key, s.child.Key} {
		for _, launch := range f.workerRuntimes[f.home].launchesFor(issue) {
			c.Launches = append(c.Launches, fmt.Sprintf("%s %s %s %s %s", issue, launch.spec.Role, launch.spec.Claim, launch.task, launch.attempt))
		}
	}
	c.Closes = s.distinctCloses(stage)
	for _, lines := range [][]string{c.ChildAttempts, c.ParentAttempts, c.ChildPulls, c.ParentPulls, c.Checks, c.Results, c.Launches} {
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
		step = fmt.Sprintf("%s:%d:%s", a.Step.ID, a.Step.Attempt, a.Step.Session)
	}
	return fmt.Sprintf("%s %s prev=%s launches=%v report=%s step=%s inputs=%+v", a.ID, a.TaskKey, a.Previous, launches, receipt, step, a.Definition.DependencyInputs)
}

func (s *boundChild) results(stage string) []string {
	t := s.t
	t.Helper()
	status, body := dispatchAnswerAs(t, s.f.board.base, http.MethodGet, "/api/v1/issues/"+s.child.Key+"/results", nil, asPerson)
	var read struct {
		Checks []struct {
			ID      string `json:"id"`
			Results []struct {
				ID        string       `json:"id"`
				Verdict   string       `json:"verdict"`
				CommitSHA string       `json:"commit_sha"`
				Role      string       `json:"role"`
				Session   string       `json:"session"`
				Actor     scratchActor `json:"actor"`
			} `json:"results"`
		} `json:"checks"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &read) != nil {
		t.Fatalf("UNKNOWN: the results of %s at %s: HTTP %d %s", s.child.Key, stage, status, body)
	}
	var lines []string
	for _, check := range read.Checks {
		for _, r := range check.Results {
			lines = append(lines, fmt.Sprintf("%s %s %s %s %s %s %+v", check.ID, r.ID, r.Verdict, r.CommitSHA, r.Role, r.Session, r.Actor))
		}
	}
	return lines
}

func (s *boundChild) viewsAgree() {
	t := s.t
	t.Helper()
	child := s.childAttempts("the child's close")
	t.Logf("DIAG census %+v", s.census)
	token := s.f.home.mintPersonalToken("bound-child-reader", "person")
	shell := cliShell{t: t, dir: t.TempDir(), session: "ses_bound_child_reader", base: s.f.board.base, token: token}
	root := liveCLICheckout(t)
	for _, issue := range []string{s.parent.Key, s.child.Key} {
		out, code := runStepRecordsCLI(shell, root, "steps", "--issue", issue)
		t.Logf("DIAG steps %s exit %d:\n%s", issue, code, out)
		out, code = runStepRecordsCLI(shell, root, "api", "--path", "/api/v2/issues/"+issue+"/workflow")
		if code != 0 {
			t.Fatalf("dispatch api --path /api/v2/issues/%s/workflow exited %d: %s", issue, code, out)
		}
		t.Logf("DIAG cli workflow %s bytes %d", issue, len(out))
	}
	out, code := runStepRecordsCLI(shell, root, "results", "--issue", s.child.Key, "--json")
	t.Logf("DIAG cli results exit %d:\n%s", code, out)
	_ = child
}

func (s *boundChild) repeatAndReplay() {
	t, f := s.t, s.f
	t.Helper()
	body := maps.Clone(s.planBody)
	composedTeam{rig: f.home}.planWriteFields(body)
	answer := f.callWith(f.clients[f.home], "parent-plan-repeat", http.MethodPut, "/api/v2/issues/"+s.parent.Key+"/plans/"+s.planID, body, http.StatusOK, http.StatusConflict)
	t.Logf("DIAG repeat answer %s", answer)
	s.same("the repeated parent reference")
	for _, issue := range []string{s.parent.Key, s.child.Key} {
		for _, event := range scratchEventsOf(t, f.board.base, issue) {
			t.Logf("DIAG event %s #%d seq %d %s by %+v %s", issue, event.ID, event.Seq, event.Type, event.Actor, event.Payload)
		}
	}
	var start scratchEvent
	for _, event := range scratchEventsOf(t, f.board.base, s.parent.Key) {
		if event.Type == "child.status" && event.Actor.Kind == "session" && start.ID == 0 {
			start = event
		}
	}
	if start.ID == 0 {
		t.Fatal("UNKNOWN: no start event of the child on the parent")
	}
	s.replay(s.parent.Key, start)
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
	t.Logf("DIAG replayed event %d on %s at stream sequence %d", event.ID, subject, again.Sequence)
}
