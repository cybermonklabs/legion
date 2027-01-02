package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered is a partial test of
// the architect's next-change policy with the fake runtime, a GitHub stand-in and a scratch Dispatch:
// its first defect comes from a late review of A, because Dispatch refuses the failed report that A's
// merger sends after the merge (TestTheMergerOfADeliveredTaskReportsADefectAfterItsMerge), and its
// second from a second late review of A, because Dispatch finds no failed check after the merge
// (TestDispatchFindsAFailedCheckAfterTheMergeOfADeliveredTask) and decides a tester's report there
// from the checks alone, so the tester's own failed report stays waiting.
//
// B, Y and W each have an implementation and a review task that attests it, and W needs Y. Y's
// implementer declares a wait of 24 hours before A merges. A merges by a GitHub webhook while B's
// implementer runs and A's retro starts beside the merge. Two late reviews of A fail it, and the
// architect records a failed check of the deployed build. The test requires each defect on the issue at the first read after it came, one message to
// the architect for each, B and A's retro to go on, the fixes of the next change to stay unstarted
// while B runs and while Y waits and W needs Y, and each fix to start exactly once, bound to its
// defect, only after Y and W are delivered and no planned work remains.
func TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered(t *testing.T) {
	t.Parallel()
	s := newBesideRun(t)
	r, client, issue := s.r, s.client, s.r.key
	base := r.repo.Head(t, "main")
	a, b, y, w := s.work("a", base), s.work("b", base), s.work("y", base), s.work("w", base)
	current := s.implementation(a, "") + s.checking("a-review", "reviewer", a, "Review a.") +
		s.implementation(b, "") + s.checking("b-review", "reviewer", b, "Review b.") +
		s.implementation(y, "") + s.checking("y-review", "reviewer", y, "Review y.") +
		s.implementation(w, "y") + s.checking("w-review", "reviewer", w, "Review w.")
	artifact := r.document("plan.md", current)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	yTask := takeAttestationTask(r, client, "y", claim.RoleImplementer, base, 0)
	wait := s.declareWait(yTask, time.Now().UTC().Truncate(time.Second).Add(24*time.Hour))
	yTask.worker.endTurn()
	if slot := typedPlanSlot(t, readTypedPlan(t, client, issue), "w"); slot.Ready || slot.LaunchReady || slot.Attempt != "" {
		t.Fatalf("UNKNOWN: W does not wait for Y before A merges: %+v", slot)
	}

	aTask := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	aTask.submit(t, client, a.published("a is ready"))
	aTask.worker.endTurn()
	s.aRun = aTask.start.Run
	s.pass(a, "a-review")
	bTask := takeAttestationTask(r, client, "b", claim.RoleImplementer, base, 0)
	bRun := s.running("B", "b", bTask)
	aMerger := s.generated("merger", aTask, a)
	retro := s.running("A's retro", "generated/retro/1/"+aTask.saved.Task, s.generated("retro", aTask, a))
	aMerge, _ := landPull(r, s.listener, a.branch, a.head, a.pull)
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver A at its protected merge", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, issue), s.aRun).Delivered
	})
	merged := readTypedPlan(t, client, issue)
	s.kept(merged, "when A merged", bRun, "")
	s.kept(merged, "when A merged", retro, "")
	_, refused := aMerger.send(t, client, report.Facts{Summary: "Incidental defect in a's merged work: an empty input loses its error.",
		Verdict: "fail", Commit: a.head, FailedTasks: []string{"a"}})
	t.Logf("product gap: Dispatch answered A's merger's failed report after the merge with %v", refused)
	aMerger.submit(t, client, s.mergeFacts(a, aMerge))
	aMerger.worker.endTurn()

	verification := r.document("verification.md", `:::check{#deployed-health when="after_merge" surface="api" run="GET /healthz on the deployed build" negative_control="Deploy a build whose health endpoint fails and require a failure."}
GET /healthz on the deployed build returns HTTP 200.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	current += s.afterMerge("a-late-review", "reviewer", a, "Review a's merged work again.") +
		s.afterMerge("a-check-review", "reviewer", a, "Review the check of a's merged work.")
	updateTypedPlan(r, artifact, 2, current, http.StatusOK)
	late := takeAttestationTask(r, client, "a-late-review", claim.RoleReviewer, a.head, a.pull, 0)
	checkReview := takeAttestationTask(r, client, "a-check-review", claim.RoleReviewer, a.head, a.pull, 0)

	reviewFailure := late.submit(t, client, report.Facts{Summary: "A's merged work has a defect: an empty input loses its error.",
		Verdict: "fail", Commit: a.head, Body: "{}", FailedTasks: []string{"a"}})
	s.besideDefect("the late review's failed report after the merge", reviewFailure.ID, true, bRun, retro)
	late.worker.endTurn()

	checkFailure := checkReview.submit(t, client, report.Facts{Summary: "The check of a's merged work fails: an empty input loses its error.",
		Verdict: "fail", Commit: a.head, Body: "{}", FailedTasks: []string{"a"}})
	s.besideDefect("the second late review's failed report after the merge", checkFailure.ID, true, bRun, retro)
	checkReview.worker.endTurn()

	deployed := s.deployedCheck(aMerge)
	s.besideDefect("the architect's failed check of the deployed build", deployed, false, bRun, retro)

	for i, receipt := range s.receipts {
		id := fmt.Sprintf("fix-%d", i+1)
		s.fixes = append(s.fixes, id)
		current += fmt.Sprintf(":::plan_task{#%s role=\"implementer\" merges=\"true\" workspace=\"worktree\" fixes_defect=%q}\nFix the defect that %s found in a's merged work.\n:::\n\n", id, receipt, receipt)
	}
	updateTypedPlan(r, artifact, 3, current, http.StatusOK)
	recorded := readTypedPlan(t, client, issue)
	s.kept(recorded, "after the next change was recorded while B runs", retro, "")
	s.kept(recorded, "after the next change was recorded while B runs", bRun, "")
	s.holds("while B runs")

	bReport := bTask.submit(t, client, b.published("b is ready"))
	bTask.worker.endTurn()
	s.pass(b, "b-review")
	bMerger := s.generated("merger", bTask, b)
	bMerge, _ := landPull(r, s.listener, b.branch, b.head, b.pull)
	bMerger.submit(t, client, s.mergeFacts(b, bMerge))
	bMerger.worker.endTurn()
	retroReport := retro.task.submit(t, client, report.Facts{Summary: "Retro of A.", Rating: new(4), RatingReason: new("The plan gave a an independent review.")})
	retro.task.worker.endTurn()
	finished := readTypedPlan(t, client, issue)
	s.kept(finished, "after B merged", bRun, bReport.ID)
	s.kept(finished, "after A's retro reported", retro, retroReport.ID)
	if !attestationAttempt(t, finished, bRun.task.start.Run).Delivered {
		t.Fatalf("UNKNOWN: B is not delivered after its merge: %+v", attestationAttempt(t, finished, bRun.task.start.Run))
	}
	s.finishRetro(bTask, b)

	s.noTurnButWaits(yTask)
	s.stillWaits(wait, yTask)
	s.holds("while Y waits and W needs Y")

	s.endWait(wait, yTask)
	yTask.submit(t, client, y.published("y is ready"))
	yTask.worker.endTurn()
	s.pass(y, "y-review")
	yMerger := s.generated("merger", yTask, y)
	s.held("after Y's review passed, while W has not run")
	yMerge, _ := landPull(r, s.listener, y.branch, y.head, y.pull)
	yMerger.submit(t, client, s.mergeFacts(y, yMerge))
	yMerger.worker.endTurn()
	s.finishRetro(yTask, y)
	wTask := takeAttestationTask(r, client, "w", claim.RoleImplementer, "", 0)
	s.held("while W runs")
	wTask.submit(t, client, w.published("w is ready"))
	wTask.worker.endTurn()
	s.pass(w, "w-review")
	wMerger := s.generated("merger", wTask, w)
	s.held("after W's review passed, before W is delivered")
	mark := len(r.rt.Calls())
	wMerge, delivered := landPull(r, s.listener, w.branch, w.head, w.pull)
	wMerger.submit(t, client, s.mergeFacts(w, wMerge))
	wMerger.worker.endTurn()
	s.finishRetro(wTask, w)

	for i, id := range s.fixes {
		fix := takeAttestationTask(r, client, id, claim.RoleImplementer, "", 0)
		s.startedOnce(fix, id, s.receipts[i], mark, delivered, yTask, wTask)
	}
	final := readTypedPlan(t, client, issue)
	want := []dispatch.WorkflowDefect{{Attempt: s.aRun, Receipt: s.receipts[0]}, {Attempt: s.aRun, Receipt: s.receipts[1]}}
	byReceipt := func(x, y dispatch.WorkflowDefect) int { return strings.Compare(x.Receipt, y.Receipt) }
	if got := slices.SortedFunc(slices.Values(final.Defects), byReceipt); !slices.Equal(got, slices.SortedFunc(slices.Values(want), byReceipt)) {
		t.Fatalf("after Y and W were delivered the issue holds task defects %+v, want %+v", got, want)
	}
	if open, all := slices.Sorted(slices.Values(s.openDefects())), slices.Sorted(slices.Values(s.receipts)); !slices.Equal(open, all) {
		t.Fatalf("after Y and W were delivered the issue holds open defects %q, want %q", open, all)
	}
	for i, id := range s.fixes {
		if final.Plan == nil || !slices.ContainsFunc(final.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id && task.FixesDefect == s.receipts[i] }) {
			t.Fatalf("the next change lacks task %s for defect %s: %+v", id, s.receipts[i], final.Plan)
		}
		s.noticedOnce(s.receipts[i])
	}
}

func (s *besideRun) besideDefect(what, receipt string, task bool, running ...besideRunning) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	if task {
		if want := (dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: receipt}); !slices.Contains(view.Defects, want) {
			t.Fatalf("%s is not on the issue at the first read after it came: defects %+v, want %+v", what, view.Defects, want)
		}
	} else if open := s.openDefects(); !slices.Contains(open, receipt) {
		t.Fatalf("%s is not on the issue at the first read after it came: open defects %q, want %s", what, open, receipt)
	}
	for _, run := range running {
		s.kept(view, "after "+what+" while B runs", run, "")
	}
	s.receipts = append(s.receipts, receipt)
	s.noticedOnce(receipt)
}

func (s *besideRun) openDefects() []string {
	var state struct {
		Blockers []struct {
			Rule string   `json:"rule"`
			Keys []string `json:"keys"`
		} `json:"blockers"`
	}
	s.r.person(http.MethodGet, "/api/v2/issues/"+s.r.key+"/close", nil, http.StatusOK, &state)
	var open []string
	for _, blocker := range state.Blockers {
		if blocker.Rule == "CLOSE_DEFECT_OPEN" {
			open = append(open, blocker.Keys...)
		}
	}
	return open
}

func (s *besideRun) noticedOnce(receipt string) {
	t := s.t
	t.Helper()
	session := s.architect.session
	var states, relayed []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		for drained := false; !drained; {
			select {
			case envelope := <-s.inbox:
				s.relayed = append(s.relayed, envelope)
			default:
				drained = true
			}
		}
		relayed = relayed[:0]
		for _, envelope := range s.relayed {
			if strings.Contains(envelope.text(), "`"+receipt+"`") {
				relayed = append(relayed, envelope.EventID)
			}
		}
		states = besideNoticeStates(s.r, session, receipt)
		return (slices.Contains(states, "message sent "+session) || slices.Contains(states, "comment sent "+session)) && len(relayed) != 0
	}) {
		t.Fatalf("the architect %s got no delivered message for defect %s: delivery states %q, %d relayed messages name it",
			session, receipt, states, len(relayed))
	}
	if len(states) != 1 || len(relayed) != 1 {
		t.Fatalf("the architect %s got %d messages for defect %s with %d relays, want one: delivery states %q, relayed events %q",
			session, len(states), receipt, len(relayed), states, relayed)
	}
}

func besideNoticeStates(r *tasksRig, session, receipt string) []string {
	t := r.t
	t.Helper()
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatalf("connect to the scratch Dispatch database: %v", err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	rows, err := db.Query(t.Context(), `with posts as (
			select 'message' as kind, m.id, m.created_at from messages m
			where m.issue_key = $1 and m.target = $2 and position($3 in m.body) > 0
			union
			select 'comment', c.id, c.created_at from comments c join delivery_intents i on i.post_kind = 'comment' and i.post_id = c.id
			where c.issue_key = $1 and i.target = $2 and position($3 in c.body) > 0
		)
		select p.kind || ' ' || coalesce(case p.kind
			when 'message' then (select d.state || ' ' || coalesce(d.session_id, '') from message_deliveries d
				where d.message_id = p.id order by d.attempt desc, d.created_at desc limit 1)
			else (select d.state || ' ' || coalesce(d.session_id, '') from comment_deliveries d
				where d.comment_id = p.id and d.target = $2 order by d.attempt desc, d.created_at desc limit 1) end, 'none')
		from posts p order by p.created_at, p.id`, r.key, "session:"+session, "`"+receipt+"`")
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the messages to the architect %s: %v", session, err)
	}
	return states
}

func (s *besideRun) noTurnButWaits(waiting attestationTask) {
	t := s.t
	t.Helper()
	var busy []string
	if !testwait.Holds(stepRecordsWait, testwait.Poll, func() bool {
		busy = busy[:0]
		for _, attempt := range readTypedPlan(t, s.client, s.r.key).Attempts {
			if attempt.ID != waiting.start.Run && attempt.Current && attempt.Report == nil && len(attempt.Launches) != 0 {
				busy = append(busy, "attempt "+attempt.Definition.ID+" has no report")
			}
		}
		for token, c := range s.r.claims {
			held, found, err := s.r.st.ReadClaim(t.Context(), token)
			if err != nil {
				t.Fatal(err)
			}
			if _, inTurn := held.OpenTurn(); found && inTurn && c.issue == s.r.key && token != s.architect.token {
				busy = append(busy, string(token)+" takes a turn")
			}
		}
		return len(busy) == 0 || s.fixStarted()
	}) {
		t.Fatalf("UNKNOWN: an agent still works while Y waits and W needs Y: %q", busy)
	}
}

func (s *besideRun) startedOnce(fix attestationTask, id, receipt string, mark int, delivered int64, waited ...attestationTask) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, s.r.key)
	for _, work := range waited {
		if !attestationAttempt(t, view, work.start.Run).Delivered {
			t.Fatalf("the next change's %s started before %s was delivered", id, work.saved.Task)
		}
	}
	attempt := attestationAttempt(t, view, fix.start.Run)
	attempts := 0
	for _, each := range view.Attempts {
		if each.Definition.ID == id {
			attempts++
		}
	}
	if attempts != 1 || attempt.Definition.FixesDefect != receipt || len(attempt.Launches) != 1 || attempt.Launches[0].Number != fix.start.Launch ||
		attempt.Launches[0].Session != fix.saved.Session || fix.start.BindingID == "" || fix.saved.BindingID != fix.start.BindingID {
		t.Fatalf("the next change's %s is not one start bound to defect %s: %d attempts, attempt %+v", id, receipt, attempts, attempt)
	}
	var starts, early int
	for i, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == fix.worker.token {
			starts++
			if i < mark {
				early++
			}
		}
	}
	if starts != 1 || early != 0 {
		t.Fatalf("the next change's %s has %d process starts, %d of them before W's delivery, want exactly one after it", id, starts, early)
	}
	db, err := pgx.Connect(t.Context(), s.r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	var granted int64
	if err := db.QueryRow(t.Context(), `select (task->>'team_seq')::bigint from workflow_task_attempts where issue_key = $1 and id = $2::uuid`,
		s.r.key, fix.start.Run).Scan(&granted); err != nil {
		t.Fatalf("read the grant of %s: %v", id, err)
	}
	if delivered <= 0 || granted < delivered {
		t.Fatalf("Dispatch granted the next change's %s at sequence %d, before W's protected delivery at sequence %d", id, granted, delivered)
	}
	t.Logf("the next change's %s started once: attempt %s launch %d binding %s, granted at sequence %d after W's delivery at %d",
		id, fix.start.Run, fix.start.Launch, fix.start.BindingID, granted, delivered)
	fix.worker.endTurn()
}
