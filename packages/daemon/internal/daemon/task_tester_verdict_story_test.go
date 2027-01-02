package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	verdictStoryNotice      = "Dispatch did not use your verdict; the recorded checks decide."
	verdictStoryOtherCommit = "abcdef0123456789abcdef0123456789abcdef01"
	verdictStoryWait        = 20 * time.Second
)

type verdictStory struct {
	r       *tasksRig
	client  *dispatch.HTTPClient
	db      *pgx.Conn
	base    string
	session string
	result  string
}

type verdictStoryEffects struct {
	Decision          string
	PassStands        bool
	FailureRounds     []report.TaskFailureRound
	NextReady         bool
	NextLaunches      int
	ReviewerProcesses int
}

type verdictStoryBaseline struct {
	view         dispatch.WorkflowSnapshot
	reports      string
	attestations string
	reviewers    int
}

// One standalone tester and the reviewer that attests it, on one issue and one tester session. The
// recorded check decides each tester report, whatever verdict it states, present or late; a report
// that is refused or comes from a retired launch changes nothing that decides or starts work, and the
// reviewer's own verdicts still decide its review.
func TestTheRecordedCheckDecidesEachTesterReportAndRefusedOrRetiredReportsChangeNothing(t *testing.T) {
	t.Parallel()
	r, client := newAttestationRig(t)
	s := &verdictStory{r: r, client: client, base: r.repo.Head(t, "main")}
	s.db = attestationProvider(r)
	recordAttestationPull(r, s.db, 9101, 9101, r.key+" tested revision", claim.IssueBranch(r.key)+".tested", s.base, s.base, time.Now())
	approveAttestationCheck(r)
	block := "dispatch://" + r.key + "/artifact/plan-md#b-"
	artifact := r.document("plan.md", fmt.Sprintf(`:::plan_task{#check role="tester" workspace="worktree"}
Test the main revision.
:::

:::plan_task{#next role="reviewer" needs=%[1]q attests=%[1]q}
Review the tested revision.
:::
`, block+"check"))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the tester and reviewer plan = %d %s, want 200", status, body)
	}
	approveTypedPlan(r)

	var first, omitted, contrary, delayed attestationTask
	var firstReceipt, historical, applied report.Receipt
	if !t.Run("an-omitted-verdict-waits-for-a-late-check", func(t *testing.T) {
		first = s.take(t, "check", claim.RoleTester)
		s.session = first.worker.session
		firstReceipt = s.accept(t, first, report.Facts{Summary: "Ran the tests before the check was recorded.", Commit: s.base, Body: "{}"}, "")
		s.requireDecision(t, firstReceipt, "waiting", "fail")
		s.requireNoEffects(t, "omitted verdict", firstReceipt.Run)
		s.recordResult(t, "fail")
		s.requireDecision(t, firstReceipt, "fail", "fail")
		s.requireFailureRound(t, firstReceipt)
		s.requireNoReviewer(t, "the late failing check")
		s.awaitReturn(t, "check", firstReceipt)
		first.worker.endTurn()
	}) {
		return
	}
	if !t.Run("an-omitted-verdict-meets-a-present-failing-check", func(t *testing.T) {
		omitted = s.take(t, "check", claim.RoleTester)
		receipt := s.accept(t, omitted, report.Facts{Summary: "Ran the tests after the check failed.", Commit: s.base, Body: "{}"}, "")
		s.requireDecision(t, receipt, "fail", "fail")
		s.requireFailureRound(t, receipt)
		s.requireNoReviewer(t, "the present failing check")
		s.awaitReturn(t, "check", receipt)
		omitted.worker.endTurn()
	}) {
		return
	}
	if !t.Run("a-positional-return-is-refused-and-a-pass-meets-a-failing-check", func(t *testing.T) {
		contrary = s.take(t, "check", claim.RoleTester)
		returnTo := 1
		kept, err := contrary.send(t, s.client, report.Facts{Summary: "Return the first step.", Verdict: "fail", Commit: s.base, Body: "{}", ReturnTo: &returnTo})
		if err == nil {
			t.Fatalf("a tester report that forces a return: %s", verdictStoryAnswer(kept, nil))
		}
		s.requireRefused(t, "the positional return", err, http.StatusBadRequest, "RUN_REPORT_INPUT")
		if rounds := s.roundsOf(s.view(t), contrary.start.Run); len(rounds) != 0 || s.attempt(t, contrary.start.Run).Report != nil {
			t.Fatalf("the refused positional return stored a report or opened rounds %+v", rounds)
		}
		receipt := s.accept(t, contrary, report.Facts{Summary: "The tests pass, I say.", Verdict: "pass", Commit: s.base, Body: "{}"}, verdictStoryNotice)
		s.requireDecision(t, receipt, "fail", "fail")
		s.requireFailureRound(t, receipt)
		s.requireNoReviewer(t, "the pass against the failing check")
		s.awaitReturn(t, "check", receipt)
		contrary.worker.endTurn()
	}) {
		return
	}
	if !t.Run("a-pass-waits-for-a-late-failing-check", func(t *testing.T) {
		s.retractResult(t)
		early := s.take(t, "check", claim.RoleTester)
		receipt := s.accept(t, early, report.Facts{Summary: "The tests pass before any check, I say.", Verdict: "pass", Commit: s.base, Body: "{}"}, verdictStoryNotice)
		s.requireDecision(t, receipt, "waiting", "fail")
		s.requireNoEffects(t, "pass verdict", receipt.Run)
		s.recordResult(t, "fail")
		s.requireDecision(t, receipt, "fail", "fail")
		s.requireFailureRound(t, receipt)
		s.requireNoReviewer(t, "the late failing check")
		s.awaitReturn(t, "check", receipt)
		early.worker.endTurn()
	}) {
		return
	}
	var retired attestationTask
	if !t.Run("refused-and-retired-reports-change-nothing-without-a-check", func(t *testing.T) {
		retired = s.take(t, "check", claim.RoleTester)
		retired.worker.exit(false)
		retired.worker.relaunched()
		s.session = ""
		delayed = s.take(t, "check", claim.RoleTester)
		s.session = delayed.worker.session
		if delayed.start.Run != retired.start.Run || delayed.start.Launch <= retired.start.Launch || delayed.start.BindingID == retired.start.BindingID {
			t.Fatalf("the relaunch gave %+v after %+v, want a later launch of the same attempt", delayed.start, retired.start)
		}
		if launch := s.launch(t, retired.start.Run, retired.start.Launch); !launch.Retired {
			t.Fatalf("the replaced launch %s/%d is not retired: %+v", retired.start.Run, retired.start.Launch, launch)
		}
		s.retractResult(t)
		historical = s.refusedWrites(t, first, retired, delayed, "without a check", "")
	}) {
		return
	}
	if !t.Run("refused-and-retired-reports-change-nothing-beside-a-passing-check", func(t *testing.T) {
		s.recordResult(t, "pass")
		s.refusedWrites(t, first, retired, delayed, "beside a passing check", historical.ID)
		s.retractResult(t)
	}) {
		return
	}
	if !t.Run("a-fail-waits-for-a-late-passing-check", func(t *testing.T) {
		before := s.reviewerProcesses()
		applied = s.accept(t, delayed, report.Facts{Summary: "The tests fail, I say.", Verdict: "fail", Commit: s.base, Body: "{}"}, verdictStoryNotice)
		s.requireDecision(t, applied, "waiting", "pass")
		s.requireNoEffects(t, "fail verdict", applied.Run)
		s.recordResult(t, "pass")
		s.requireDecision(t, applied, "pass", "pass")
		s.awaitReviewer(t, before)
		if rounds := s.roundsOf(s.view(t), applied.Run); len(rounds) != 0 {
			t.Fatalf("the passing check left rounds %+v on the failed-by-verdict attempt %s", rounds, applied.Run)
		}
		kept, err := s.client.RunReportReceipt(t.Context(), r.key, historical.Run, historical.ID)
		current := s.attempt(t, applied.Run)
		if err != nil || kept.Status != report.Historical || kept.ID == applied.ID || current.Report == nil || current.Report.ID != applied.ID {
			t.Fatalf("the retired launch's receipt reads %+v (%v) beside the applied %s, want it kept apart as history", kept, err, applied.ID)
		}
		delayed.worker.endTurn()
	}) {
		return
	}
	var review attestationTask
	if !t.Run("the-reviewer-fails-its-review-and-returns-the-tester", func(t *testing.T) {
		review = s.take(t, "next", claim.RoleReviewer)
		receipt := s.accept(t, review, report.Facts{Summary: "The change does not hold up.", Verdict: "fail", Commit: s.base, Body: "{}"}, "")
		s.awaitSelected(t, receipt)
		s.requireDecision(t, receipt, "fail", "fail")
		review.worker.endTurn()
	}) {
		return
	}
	if !t.Run("a-fail-meets-a-present-passing-check-and-the-reviewer-passes", func(t *testing.T) {
		again := s.take(t, "check", claim.RoleTester)
		receipt := s.accept(t, again, report.Facts{Summary: "The tests fail, I say again.", Verdict: "fail", Commit: s.base, Body: "{}"}, verdictStoryNotice)
		s.requireDecision(t, receipt, "pass", "pass")
		if rounds := s.roundsOf(s.view(t), receipt.Run); len(rounds) != 0 {
			t.Fatalf("the fail verdict acted against the passing check: %+v", verdictStoryEffects{Decision: s.attempt(t, receipt.Run).Decision, FailureRounds: rounds})
		}
		again.worker.endTurn()
		second := s.take(t, "next", claim.RoleReviewer)
		if second.start.Run == review.start.Run || second.start.BindingID == review.start.BindingID {
			t.Fatalf("the reviewer's second attempt %+v reuses the first %+v", second.start, review.start)
		}
		passed := s.accept(t, second, report.Facts{Summary: "The change holds up.", Verdict: "pass", Commit: s.base, Body: "{}"}, "")
		s.requireDecision(t, passed, "pass", "pass")
		second.worker.endTurn()
	}) {
		return
	}
}

func (s *verdictStory) take(t *testing.T, task string, role claim.Role) attestationTask {
	t.Helper()
	taken := takeAttestationTask(s.r, s.client, task, role, s.base, 0)
	if taken.placement.Revision != s.base {
		t.Fatalf("the %s launch is bound to %s, want the tested revision %s", task, taken.placement.Revision, s.base)
	}
	if role == claim.RoleTester && s.session != "" && taken.worker.session != s.session {
		t.Fatalf("the tester's attempt %s runs in session %s, want the one tester session %s", taken.start.Run, taken.worker.session, s.session)
	}
	return taken
}

func (s *verdictStory) launch(t *testing.T, run string, number uint64) dispatch.WorkflowLaunch {
	t.Helper()
	for _, launch := range s.attempt(t, run).Launches {
		if launch.Number == number {
			return launch
		}
	}
	t.Fatalf("attempt %s has no launch %d", run, number)
	return dispatch.WorkflowLaunch{}
}

func (s *verdictStory) view(t *testing.T) dispatch.WorkflowSnapshot {
	t.Helper()
	return readTypedPlan(t, s.client, s.r.key)
}

func (s *verdictStory) attempt(t *testing.T, id string) dispatch.WorkflowAttempt {
	t.Helper()
	return attestationAttempt(t, s.view(t), id)
}

func (s *verdictStory) accept(t *testing.T, task attestationTask, facts report.Facts, notice string) report.Receipt {
	t.Helper()
	receipt, err := task.send(t, s.client, facts)
	if err != nil {
		var refused *dispatch.Error
		if errors.As(err, &refused) {
			t.Fatalf("record the tester's report: status=%d body=%s", refused.Status, refused.Error())
		}
		t.Fatalf("record the tester's report: %v", err)
	}
	if receipt.Status != report.Accepted || !receipt.ForLaunch(s.r.key, task.start.Run, task.start.Launch, task.saved.Session) {
		t.Fatalf("the report of %s answered %+v, want an accepted receipt of its launch", task.start.Run, receipt)
	}
	if receipt.Notice != notice {
		t.Fatalf("the receipt %s tells the tester %q, want %q", receipt.ID, receipt.Notice, notice)
	}
	kept, err := s.client.RunReportReceipt(t.Context(), s.r.key, task.start.Run, receipt.ID)
	if err != nil || kept.ID != receipt.ID || kept.Notice != notice || !kept.Facts.SameAs(facts) {
		t.Fatalf("read back the receipt %s = %+v (%v), want the same receipt and notice %q", receipt.ID, kept, err, notice)
	}
	return receipt
}

func (s *verdictStory) requireDecision(t *testing.T, receipt report.Receipt, now, checks string) {
	t.Helper()
	later := ""
	if now != checks {
		later = ", and " + now + " until the check is recorded"
	}
	var view dispatch.WorkflowSnapshot
	var got string
	deadline := time.Now().Add(verdictStoryWait)
	for {
		view = s.view(t)
		attempt := attestationAttempt(t, view, receipt.Run)
		if attempt.Report == nil || attempt.Report.ID != receipt.ID {
			t.Fatalf("attempt %s holds report %+v, want %s", receipt.Run, attempt.Report, receipt.ID)
		}
		got = attempt.Decision
		if now == "waiting" || got != "" && got != "waiting" || time.Now().After(deadline) {
			break
		}
		time.Sleep(testwait.Poll)
	}
	if got != now {
		t.Fatalf("the report %s has stored decision %q at cursor %d, want %q from the recorded check%s", receipt.ID, got, view.Revision, checks, later)
	}
}

func (s *verdictStory) roundsOf(view dispatch.WorkflowSnapshot, attempt string) []report.TaskFailureRound {
	var rounds []report.TaskFailureRound
	for _, round := range view.FailureRounds {
		if slices.Contains(round.Members, attempt) || slices.Contains(round.Failed, attempt) {
			rounds = append(rounds, round)
		}
	}
	return rounds
}

func (s *verdictStory) effects(t *testing.T, attempt string) verdictStoryEffects {
	t.Helper()
	view := s.view(t)
	got := attestationAttempt(t, view, attempt)
	launches := 0
	for _, next := range taskAttempts(view, "next") {
		launches += len(next.Launches)
	}
	return verdictStoryEffects{Decision: got.Decision, PassStands: got.PassStands, FailureRounds: s.roundsOf(view, attempt),
		NextReady: typedPlanSlot(t, view, "next").Ready, NextLaunches: launches, ReviewerProcesses: s.reviewerProcesses()}
}

func (s *verdictStory) requireNoEffects(t *testing.T, verdict, attempt string) {
	t.Helper()
	got := s.effects(t, attempt)
	if got.PassStands || len(got.FailureRounds) != 0 || got.NextReady || got.NextLaunches != 0 || got.ReviewerProcesses != 0 {
		t.Fatalf("the %s acted before the checks decided: %+v", verdict, got)
	}
}

func (s *verdictStory) requireFailureRound(t *testing.T, receipt report.Receipt) {
	t.Helper()
	testwait.WithinPolling(t, verdictStoryWait, testwait.Poll, "the failure round of report "+receipt.ID, func() bool {
		view := s.view(t)
		if rounds := s.roundsOf(view, receipt.Run); len(rounds) > 0 {
			return true
		}
		return slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool { return slices.Contains(a.Findings, receipt.ID) })
	})
}

func (s *verdictStory) reviewerProcesses() int {
	n := 0
	for _, call := range s.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Role == claim.RoleReviewer {
			n++
		}
	}
	return n
}

func (s *verdictStory) requireNoReviewer(t *testing.T, what string) {
	t.Helper()
	view := s.view(t)
	if slot := typedPlanSlot(t, view, "next"); slot.Ready || slot.Attempt != "" || len(taskAttempts(view, "next")) != 0 || s.reviewerProcesses() != 0 {
		t.Fatalf("the reviewer started after %s: slot %+v, %d reviewer processes", what, slot, s.reviewerProcesses())
	}
}

func (s *verdictStory) awaitReviewer(t *testing.T, before int) {
	t.Helper()
	testwait.WithinPolling(t, verdictStoryWait, testwait.Poll, "the reviewer's launch after the passing check", func() bool {
		s.r.attach()
		view := s.view(t)
		launched := slices.ContainsFunc(taskAttempts(view, "next"), func(a dispatch.WorkflowAttempt) bool {
			return slices.ContainsFunc(a.Launches, func(l dispatch.WorkflowLaunch) bool { return !l.Retired && l.Session != "" })
		})
		return launched && s.reviewerProcesses() > before
	})
}

func (s *verdictStory) awaitReturn(t *testing.T, task string, failure report.Receipt) string {
	t.Helper()
	var next string
	testwait.WithinPolling(t, verdictStoryWait, testwait.Poll, "the return of "+task+" after report "+failure.ID, func() bool {
		view := s.view(t)
		for _, a := range view.Attempts {
			if slices.Contains(a.Findings, failure.ID) && a.Definition.ID == task && a.Report == nil {
				next = a.ID
				return typedPlanSlot(t, view, task).Attempt == a.ID
			}
		}
		return false
	})
	return next
}

func (s *verdictStory) awaitSelected(t *testing.T, failure report.Receipt) {
	t.Helper()
	deadline := time.Now().Add(verdictStoryWait)
	var state *report.TaskRoundState
	for time.Now().Before(deadline) {
		view := s.view(t)
		attempt := attestationAttempt(t, view, failure.Run)
		state = attempt.RoundState
		returned := slices.ContainsFunc(view.Attempts, func(a dispatch.WorkflowAttempt) bool {
			return a.Definition.ID == "check" && slices.Contains(a.Findings, failure.ID)
		})
		if returned || state != nil && state.Selected == failure.Run {
			return
		}
		time.Sleep(testwait.Poll)
	}
	t.Fatalf("the daemon cannot return the exact selected attempt %s: %+v", failure.Run, state)
}

func (s *verdictStory) recordResult(t *testing.T, verdict string) {
	t.Helper()
	s.result = recordAttestationCheck(s.r, s.base, verdict)
	if verdict == "pass" {
		awaitAttestationCheck(s.r, s.client, s.base, "yes", "")
	} else {
		awaitAttestationCheck(s.r, s.client, s.base, "no", "fail")
	}
}

func (s *verdictStory) retractResult(t *testing.T) {
	t.Helper()
	s.r.person(http.MethodPost, "/api/v1/results/"+s.result+"/retract", map[string]string{"reason": "The check runs again."}, http.StatusCreated, nil)
	s.result = ""
	testwait.WithinPolling(t, verdictStoryWait, testwait.Poll, "the retracted check at "+s.base, func() bool {
		for _, set := range s.view(t).Checks {
			if set.Head != s.base || !set.Current || set.Serial == 0 {
				continue
			}
			for _, check := range set.Checks {
				if check.ID == attestationCheck && check.State != "yes" && check.Reason != "fail" {
					return true
				}
			}
		}
		return false
	})
}

func (s *verdictStory) baseline(t *testing.T) verdictStoryBaseline {
	t.Helper()
	var reports string
	if err := s.db.QueryRow(t.Context(), `select coalesce(string_agg(id::text || ' ' || run_id::text || ' ' || launch::text || ' ' || coalesce(task_decision, ''), ', ' order by id), '')
		from workflow_run_reports where issue_key = $1`, s.r.key).Scan(&reports); err != nil {
		t.Fatalf("read the report collection of %s: %v", s.r.key, err)
	}
	attestations, err := personGet(&http.Client{Timeout: 10 * time.Second}, s.r.dispatch.base, "step-records", "/api/v2/issues/"+s.r.key+"/attestations")
	if err != nil {
		t.Fatalf("read the attestations of %s: %v", s.r.key, err)
	}
	return verdictStoryBaseline{view: s.view(t), reports: reports, attestations: string(attestations), reviewers: s.reviewerProcesses()}
}

func (s *verdictStory) requireUnchanged(t *testing.T, write string, before verdictStoryBaseline, current string, kept string) {
	t.Helper()
	after := s.baseline(t)
	got := attestationAttempt(t, after.view, current)
	if got.Report != nil || got.Decision != "" || got.PassStands || typedPlanSlot(t, after.view, "check").Attempt != current ||
		typedPlanSlot(t, after.view, "next").Ready || len(s.roundsOf(after.view, current)) != 0 || len(taskAttempts(after.view, "next")) != 0 {
		t.Fatalf("the %s changed the current attempt %s or released its dependent: %+v", write, current, got)
	}
	if kept == "" && after.reports != before.reports || kept != "" && !strings.Contains(after.reports, kept) ||
		after.reviewers != before.reviewers || after.attestations != before.attestations {
		t.Fatalf("the %s changed the report collection, the attestations or the reviewer's launches: reports %q, was %q; attestations %s, was %s; reviewer processes %d, was %d",
			write, after.reports, before.reports, after.attestations, before.attestations, after.reviewers, before.reviewers)
	}
}

func (s *verdictStory) requireRefused(t *testing.T, write string, err error, status int, code string) {
	t.Helper()
	var refused *dispatch.Error
	if !errors.As(err, &refused) || refused.Status != status || refused.Code != code {
		t.Fatalf("the %s write answered %v, want HTTP %d %s", write, err, status, code)
	}
}

func (s *verdictStory) refusedWrites(t *testing.T, other, retired, current attestationTask, evidence, history string) report.Receipt {
	t.Helper()
	facts := report.Facts{Summary: "Ran the tests.", Verdict: "pass", Commit: s.base, Body: "{}"}
	send := func(run string, launch uint64, binding, session string, facts report.Facts) (report.Receipt, error) {
		return s.client.SubmitRunReport(t.Context(), s.r.key, run, report.Submission{Launch: launch, BindingID: binding, Session: session, Facts: facts})
	}
	for _, write := range []struct {
		name    string
		run     string
		launch  uint64
		binding string
		session string
		commit  string
		status  int
		code    string
	}{
		{"invalid-binding", current.start.Run, current.start.Launch, uuid.NewString(), current.saved.Session, s.base, http.StatusConflict, "RUN_REPORT_CONFLICT"},
		{"wrong-reporter", current.start.Run, current.start.Launch, current.start.BindingID, "verdict-story-intruder", s.base, http.StatusForbidden, "RUN_REPORT_FORBIDDEN"},
		{"wrong-commit", current.start.Run, current.start.Launch, current.start.BindingID, current.saved.Session, verdictStoryOtherCommit, http.StatusConflict, "RUN_REPORT_CONFLICT"},
		{"another-attempts-run", other.start.Run, other.start.Launch, current.start.BindingID, current.saved.Session, s.base, http.StatusConflict, "RUN_REPORT_CONFLICT"},
	} {
		before := s.baseline(t)
		sent := facts
		sent.Summary = "Ran the tests " + evidence + "."
		sent.Commit = write.commit
		receipt, err := send(write.run, write.launch, write.binding, write.session, sent)
		if err == nil {
			t.Fatalf("the %s write %s: %s", write.name, evidence, verdictStoryAnswer(receipt, nil))
		}
		s.requireRefused(t, write.name+" "+evidence, err, write.status, write.code)
		s.requireUnchanged(t, write.name+" write "+evidence, before, current.start.Run, "")
	}
	before := s.baseline(t)
	kept, err := retired.send(t, s.client, facts)
	if err != nil || kept.Status != report.Historical || kept.Run != retired.start.Run || kept.ID == "" || history != "" && kept.ID != history {
		if err == nil {
			t.Fatalf("the retired launch's report %s was taken as live: %+v", evidence, kept)
		}
		t.Fatalf("the retired launch's report %s answered %v, want its one historical receipt beside the current launch %s/%d", evidence, err, current.start.Run, current.start.Launch)
	}
	s.requireUnchanged(t, "retired launch's report "+evidence, before, current.start.Run, kept.ID)
	return kept
}

func verdictStoryAnswer(receipt report.Receipt, err error) string {
	if err != nil {
		return err.Error()
	}
	body, _ := json.Marshal(receipt)
	return fmt.Sprintf("status=%d body=%s", http.StatusOK, body)
}
