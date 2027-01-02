package daemon

import (
	"fmt"
	"net/http"
	"os"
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

// TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered runs the issue
// architect's next-change policy with the fake runtime, a GitHub stand-in and a scratch Dispatch.
// B, Y and W each have an implementation and a review task that attests it, and W needs Y. Y's
// implementer declares a wait of 24 hours before A merges. A merges by a GitHub webhook while B's
// implementer runs and A's retro starts beside the merge. While both run, A's merger reports a
// defect after the merge (R23), a recorded failed check after the merge fails the tester's waiting
// report of A, and the architect records a failed check of the deployed build. The first two are
// task defects, read from the issue's workflow; Dispatch keeps the third as an open defect of the
// issue, read from the issue's close state (GET /api/v2/issues/<key>/close). The merger's defect and
// the deployed result are read once, right after Dispatch answers the write that brought each. Dispatch
// settles a check result after it answers the result's write, so the failed check's defect is read in
// the first workflow read that shows the tester's report settled. The test requires one delivered
// message to the architect for each defect, B and A's retro to go on, the fixes of the next change
// to stay unstarted while B runs and while Y waits and W needs Y, and each fix to start exactly once,
// bound to its defect, only after Y and W are delivered and no planned work remains. It runs in
// //packages/daemon/internal/daemon:defect_beside_run_next_change_test, which sets
// LEGION_TEST_DEFECT_BESIDE_RUN.
func TestDefectsBesideARunHoldTheDaemonsNextChangeUntilTheWaitingWorkIsDelivered(t *testing.T) {
	if os.Getenv("LEGION_TEST_DEFECT_BESIDE_RUN") == "" {
		t.Skip("runs in //packages/daemon/internal/daemon:defect_beside_run_next_change_test")
	}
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
	mergerDefect, err := aMerger.send(t, client, report.Facts{Summary: "Incidental defect in a's merged work: an empty input loses its error.",
		Verdict: "fail", Commit: a.head, FailedTasks: []string{"a"}})
	if err != nil {
		t.Fatalf("Dispatch refused the defect report that A's merger sent after the merge under R23: %v", err)
	}
	afterReport := readTypedPlan(t, client, issue)
	s.besideDefect("the merger's defect report after the merge", mergerDefect.ID, &afterReport, bRun, retro)
	aMerger.worker.endTurn()

	verification := r.document("verification.md", `:::check{#proof when="before_merge" surface="cli" run="check the change" negative_control="Break the change and require a failure."}
Each change passes its proof on its reported revision.
:::

:::check{#deployed-health when="after_merge" surface="api" run="GET /healthz on the deployed build" negative_control="Deploy a build whose health endpoint fails and require a failure."}
GET /healthz on the deployed build returns HTTP 200.
:::
`)
	r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	for _, work := range []besideWork{b, y, w} {
		r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
			"check": "proof", "verdict": "pass", "commit": work.head, "surface": "cli", "run": "check " + work.id,
			"observed": "The proof of " + work.id + " passed.", "negative_control": "Break the change and require a failure.",
		}, http.StatusCreated, nil)
	}
	current += s.afterMerge("a-test", "tester", a, "Test a's merged work.")
	updateTypedPlan(r, artifact, 2, current, http.StatusOK)
	tester := takeAttestationTask(r, client, "a-test", claim.RoleTester, a.head, a.pull, 0)
	testReport := tester.submit(t, client, report.Facts{Summary: "Tested a.", Verdict: "pass", Commit: a.head, Body: "{}"})
	if decision := attestationAttempt(t, readTypedPlan(t, client, issue), tester.start.Run).Decision; decision != "waiting" {
		t.Fatalf("UNKNOWN: the tester's report of a was decided %q before its check ran, want waiting", decision)
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
		"check": "proof", "verdict": "fail", "commit": a.head, "surface": "cli", "run": "check a",
		"observed": "The proof of a failed after its merge.", "negative_control": "Break the change and require a failure.",
	}, http.StatusCreated, nil)
	var settled dispatch.WorkflowSnapshot
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to settle the tester's waiting report of a from the failed check", func() bool {
		settled = readTypedPlan(t, client, issue)
		return attestationAttempt(t, settled, tester.start.Run).Decision != "waiting"
	})
	s.besideDefect("the failed check after the merge", testReport.ID, &settled, bRun, retro)
	tester.worker.endTurn()

	deployed := s.deployedCheck(aMerge)
	s.besideDefect("the architect's failed check of the deployed build", deployed, nil, bRun, retro)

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
		s.boundOnce(fix, id, s.receipts[i], mark, delivered, yTask, wTask)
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

func (s *besideRun) besideDefect(what, receipt string, first *dispatch.WorkflowSnapshot, running ...besideRunning) {
	t := s.t
	t.Helper()
	if first != nil {
		if want := (dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: receipt}); !slices.Contains(first.Defects, want) {
			t.Fatalf("%s is not on the issue at the first read after it came: defects %+v, want %+v", what, first.Defects, want)
		}
	} else if open := s.openDefects(); !slices.Contains(open, receipt) {
		t.Fatalf("%s is not on the issue at the first read after it came: open defects %q, want %s", what, open, receipt)
	}
	view := readTypedPlan(t, s.client, s.r.key)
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
