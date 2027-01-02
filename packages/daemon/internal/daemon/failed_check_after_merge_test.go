package daemon

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestDispatchFindsAFailedCheckAfterTheMergeOfADeliveredTask is the second defect source of the
// check v-defect-beside-run, "Dispatch finds a failed check after the merge", with the fake runtime,
// a GitHub stand-in and a scratch Dispatch. It reads those words as a failed result of A's approved
// before_merge check, recorded after A merged at A's reported head before the tester reports, and
// at the merge commit after the tester reports. Dispatch records a defect for A's delivered attempt.
func TestDispatchFindsAFailedCheckAfterTheMergeOfADeliveredTask(t *testing.T) {
	t.Parallel()
	t.Run("reported_head", func(t *testing.T) {
		t.Parallel()
		checkFailureAfterDelivery(t, false, false)
	})
	t.Run("merge_commit", func(t *testing.T) {
		t.Parallel()
		checkFailureAfterDelivery(t, true, false)
	})
}

func TestAPreMergePassDoesNotSettleTheTesterOfADeliveredTask(t *testing.T) {
	t.Parallel()
	checkFailureAfterDelivery(t, true, true)
}

func checkFailureAfterDelivery(t *testing.T, atMerge, preMergePass bool) {
	t.Helper()
	s := newBesideRun(t)
	r, client, issue := s.r, s.client, s.r.key
	base := r.repo.Head(t, "main")
	a := s.work("a", base)
	current := s.implementation(a, "") + s.checking("a-review", "reviewer", a, "Review a.")
	artifact := r.document("plan.md", current)
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("the architect's registration of the plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	aTask := takeAttestationTask(r, client, "a", claim.RoleImplementer, base, 0)
	aTask.submit(t, client, a.published("a is ready"))
	aTask.worker.endTurn()
	s.aRun = aTask.start.Run
	s.pass(a, "a-review")
	aMerger := s.generated("merger", aTask, a)
	approveCheck := func() {
		t.Helper()
		verification := r.document("verification.md", `:::check{#a-proof when="before_merge" surface="cli" run="check a" negative_control="Break a and require a failure."}
a passes on its reported revision.
:::
`)
		r.person(http.MethodPost, "/api/v1/artifacts/"+verification+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
	}
	if preMergePass {
		approveCheck()
		r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
			"check": "a-proof", "verdict": "pass", "commit": a.head, "surface": "cli", "run": "check a",
			"observed": "The check of a passed before its merge.", "negative_control": "Break a and require a failure.",
		}, http.StatusCreated, nil)
	}
	aMerge, delivery := landPull(r, s.listener, a.branch, a.head, a.pull)
	aMerger.submit(t, client, s.mergeFacts(a, aMerge))
	aMerger.worker.endTurn()
	testwait.WithinPolling(t, stepRecordsWait, testwait.Poll, "Dispatch to deliver A at its protected merge", func() bool {
		return attestationAttempt(t, readTypedPlan(t, client, issue), s.aRun).Delivered
	})

	if !preMergePass {
		approveCheck()
	}
	updateTypedPlan(r, artifact, 2, current+s.afterMerge("a-test", "tester", a, "Test a's merged work."), http.StatusOK)
	tester := takeAttestationTask(r, client, "a-test", claim.RoleTester, a.head, a.pull, 0)
	facts := report.Facts{Summary: "Tested a.", Verdict: "pass", Commit: a.head, Body: "{}"}
	db, err := pgx.Connect(t.Context(), r.dispatch.database)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close(testwait.Context(t)) }()
	awaitCheckSettlement := func() {
		t.Helper()
		testwait.WithinPolling(t, testwait.Bounded(t, 25*time.Second, testwait.Margin()), 100*time.Millisecond, "Dispatch to settle the owed checks", func() bool {
			var pending bool
			if err := db.QueryRow(t.Context(), `select exists(select from check_states_owed where issue_key = $1)`, issue).Scan(&pending); err != nil {
				t.Fatal(err)
			}
			return !pending
		})
	}
	var testReport report.Receipt
	if atMerge {
		testReport = tester.submit(t, client, facts)
		if decision := attestationAttempt(t, readTypedPlan(t, client, issue), tester.start.Run).Decision; decision != "waiting" {
			t.Fatalf("UNKNOWN: the tester's report of a was decided %q before its check ran, want waiting", decision)
		}
		if preMergePass {
			awaitCheckSettlement()
			tested := attestationAttempt(t, readTypedPlan(t, client, issue), tester.start.Run)
			state, err := client.ReadCloseState(t.Context(), issue)
			if tested.Decision != "waiting" || tested.PassStands || err != nil || state.State != "open" {
				t.Errorf("the check before the merge left the tester %q (standing pass %t) and close state %q (%v), want waiting and open",
					tested.Decision, tested.PassStands, state.State, err)
			}
		}
	}
	commit := a.head
	if atMerge {
		commit = aMerge
	}
	var recorded struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}
	r.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
		"check": "a-proof", "verdict": "fail", "commit": commit, "surface": "cli", "run": "check a",
		"observed": "The check of a failed after its merge.", "negative_control": "Break a and require a failure.",
	}, http.StatusCreated, &recorded)
	resultID := recorded.Result.ID
	if resultID == "" {
		t.Fatal("the failed check did not return its recorded result ID")
	}
	if !atMerge {
		awaitCheckSettlement()
		testReport = tester.submit(t, client, facts)
	}

	want := dispatch.WorkflowDefect{Attempt: s.aRun, Receipt: testReport.ID}
	var view dispatch.WorkflowSnapshot
	if !testwait.Holds(testwait.Bounded(t, 35*time.Second, testwait.Margin()), testwait.Poll, func() bool {
		view = readTypedPlan(t, client, issue)
		return slices.Contains(view.Defects, want)
	}) {
		t.Fatalf("the failed check after the merge is not on the issue at the first read after it came: defects %+v, want %+v; the tester's report is decided %q; the issue's checks are %+v",
			view.Defects, want, attestationAttempt(t, view, tester.start.Run).Decision, view.Checks)
	}
	aAttempts := 0
	for _, attempt := range view.Attempts {
		if attempt.Definition.ID == "a" {
			aAttempts++
		}
	}
	if !slices.Equal(view.Defects, []dispatch.WorkflowDefect{want}) ||
		!attestationAttempt(t, view, s.aRun).Delivered || typedPlanSlot(t, view, "a").Attempt != s.aRun ||
		aAttempts != 1 || len(view.FailureRounds) != 0 {
		t.Fatalf("the failed check did not leave one defect and the original delivery: defects %+v, attempts of A %d, failure rounds %+v",
			view.Defects, aAttempts, view.FailureRounds)
	}
	if decision := attestationAttempt(t, view, tester.start.Run).Decision; decision != "pass" {
		t.Fatalf("the check against delivered work left the tester's report %q, want pass with a defect", decision)
	}
	for _, state := range view.Checks {
		if state.Head == a.head || state.Head == aMerge {
			t.Fatalf("the closed pull gained a published check set at %s", state.Head)
		}
	}
	var evidence []string
	if err := db.QueryRow(t.Context(), `select task #> '{tested_failure,results}' from workflow_task_attempts where issue_key = $1 and id = $2`,
		issue, tester.start.Run).Scan(&evidence); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(evidence, []string{resultID}) {
		t.Fatalf("the tester's defect kept result evidence %v, want the failed result %s at %s", evidence, resultID, commit)
	}
	tester.worker.endTurn()
	s.finishRetro(aTask, a)

	repair := s.work("repair", aMerge)
	change := fmt.Sprintf(`:::plan_task{#repair role="implementer" merges="true" workspace="worktree" fixes_defect=%q}
Repair the defect in A.
:::

`, testReport.ID)
	mark := len(r.rt.Calls())
	updateTypedPlan(r, artifact, 3, current+s.afterMerge("a-test", "tester", a, "Test a's merged work.")+
		change+s.checking("repair-review", "reviewer", repair, "Review the repair."), http.StatusOK)
	fix := takeAttestationTask(r, client, "repair", claim.RoleImplementer, aMerge, 0)
	s.boundOnce(fix, "repair", testReport.ID, mark, delivery, aTask)
}
