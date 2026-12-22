// The whole daemon writes the record of each step of an issue onto the real Dispatch of this
// package's tests (startScratchDispatchOn), and a reader reads the records of the issue back with
// GET /api/v1/issues/{key}/steps, the read `dispatch steps` and the tab Steps make.
//
// Each test boots the whole daemon (startDaemonLogging) over the package's broker, the real store,
// the real outbox and the real Dispatch client, and walks an issue, from planning to done or
// through the part of the walk the records it reads need (planning alone, or a child of the walk's
// issue from its review to its retro), through the transports production has: each role's agent
// over the worker stream and HTTP routes, with the handoff report written under its session, plus
// GitHub's merge envelope and the architect's sign-off.
//
// The outage and rollback cases keep Dispatch's report writes distinct from its queued step records.
// What is stood in for is outside the records: GitHub's REST API (stepRecordsGitHub), and the
// panes, which the fake runtime launches and the test plays.
package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	// stepRecordsHead is the head of the issue's pull request, which every completion and review
	// of the walk names.
	stepRecordsHead = "5e7f00d5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	// stepRecordsBase is the main tip GitHub returns beside stepRecordsHead.
	stepRecordsBase = "4e6f10c5a1b2c3d4e5f60718293a4b5c6d7e8f90"
	// stepRecordsPerson is the account with write access whose reviews decide each round.
	stepRecordsPerson = "a-person"
	// stepRecordsModel is the model an agent of the walk answers with when its launch's spec names
	// none, as every launch of Legion's own roles does, until its test gives the agent another
	// (stepClaimant.model), as Oh My Pi's message_end names it: provider and model.
	stepRecordsModel = "stand-in/model"
	// stepRecordsWait bounds each wait of the walk on the daemon, which a loaded machine slows.
	stepRecordsWait = 2 * time.Minute
)

// stepRecordsTen is the walk's ten records, as a walk to done with one failed review leaves them:
// each of the task default; the failed review returns the issue to step 2, implementing. The
// owner's sign-off starts the merge and the retro beside it in one transition.
var stepRecordsTen = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 2, attempt: 2, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 3, attempt: 2, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "failed", returnedTo: new(2)},
	{kind: "step", step: 4, attempt: 2, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

// The read of an issue's steps: one issue walks to done with one failed review, and the read of the
// issue lists its ten steps, each with its role, type, agent, attempt, start, end and result, and
// each record of kind step with the model that answered it. The run started after the retro beside
// the merge, so the read lists the merge and the retro as the owner's sign-off starts them, in its
// one transition (besideTheMerge), and the retro's record names its rating of the plan. The walk
// reads no line past the sign-off: the implementer does its retro wherever the sign-off moved the
// issue, so the read alone says how the two ran. The control deletes the failed review's record
// from Dispatch's store, its node and its tuples, and the same assertion must then name the
// missing record.
func TestTheReadOfAnIssueListsEachStepThatRan(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.review("changes", phase.Implementing)
	r.implement()
	r.test()
	r.review("approve", phase.Accepting)
	into, rating := r.signOff(r.key), stepRecordsRating
	r.work(claim.RoleImplementer, "", retroCompletionIn(into, &rating), phase.Merging)
	r.merge()
	var read stepRecordsRead
	r.waitSteps("the ten records of the walk, the merge and the retro started together", func(got stepRecordsRead) error {
		read = got
		if err := stepsHold(got, stepRecordsTen); err != nil {
			return err
		}
		return besideTheMerge(got, stepRecordsRating)
	})
	failed := read.find("step", 4, 1)

	t.Run("control", func(t *testing.T) {
		r.deleteNode(failed.ID)
		read, err := r.readSteps()
		if err != nil {
			t.Fatalf("read the issue's steps after the delete: %v", err)
		}
		err = stepsHold(read, stepRecordsTen)
		if err == nil || !strings.Contains(err.Error(), "step 4 attempt 1") {
			t.Fatalf("the assertion over a read without the failed review's record = %v, want an error naming step 4 attempt 1", err)
		}
	})
}

func TestAReviewCompletionVerdictMovesTheRoundWithNoGitHubReview(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	run := roleEntryRun(t, r.st.Pool(), r.key, claim.RoleReviewer)
	if run.Claim != reviewer.token || run.Entry.Given == "" {
		t.Fatalf("before completion the review run is %+v, want a task given to %s", run, reviewer.token)
	}
	if row := r.phaseOf(claim.RoleReviewer); !row.CompletedAt.IsZero() || row.Decision != nil && row.Decision.State != "" {
		t.Fatalf("before completion the review row is %+v, want no completion or decision", row)
	}

	req := api.HandoffCompleteRequest{
		Summary: "The implementation satisfies the spec.",
		Verdict: "approve",
		Commit:  stepRecordsHead,
	}
	req.Report = reviewHandoffReport(r.key, reviewer.session, req)
	if status, body := r.complete(reviewer, req); status != http.StatusOK {
		t.Fatalf("the reviewer's approve completion at %s = %d %s, want 200 without a GitHub review", req.Commit, status, body)
	}
	r.waitPhase(phase.Accepting)

	// A worker that lost the reply retries while it still holds the same turn, with a fresh grant.
	status, body := r.complete(reviewer, req)
	var failure api.Failure
	if status != http.StatusConflict || json.Unmarshal([]byte(body), &failure) != nil || failure.Code != "HANDOFF_ALREADY_RECORDED" {
		t.Fatalf("retry of the same review completion = %d %s, want 409 HANDOFF_ALREADY_RECORDED", status, body)
	}
	reviewer.endTurn()

	row := r.phaseOf(claim.RoleReviewer)
	if d := row.Decision; d == nil || d.State != "approved" || d.Head != stepRecordsHead || d.Review != 0 {
		t.Fatalf("the stored review decision = %+v, want approved at %s without a GitHub review ID", d, stepRecordsHead)
	}
	if row.Claim != reviewer.token || row.CompletedAt.IsZero() || row.HandoffCommit != stepRecordsHead || row.HandoffRecord == "" ||
		row.HandoffVersion != 1 || row.HandoffSession != reviewer.session || row.HandoffReport != req.Report {
		t.Fatalf("the stored review completion = %+v, want the reviewer's report and version 1 at %s", row, stepRecordsHead)
	}
	r.github.reviews.mu.Lock()
	submitted := r.github.reviews.last
	r.github.reviews.mu.Unlock()
	if submitted != 0 {
		t.Fatalf("the daemon submitted %d GitHub reviews, want none", submitted)
	}

	var handoffs struct {
		Total int `json:"total"`
		Items []struct {
			ID          string `json:"id"`
			Version     int    `json:"version"`
			Body        string `json:"body"`
			StepSession string `json:"step_session"`
		} `json:"items"`
	}
	r.person(http.MethodGet, "/api/v2/issues/"+r.key+"/handoffs?phase=review&include=body", nil, http.StatusOK, &handoffs)
	if handoffs.Total != 1 || len(handoffs.Items) != 1 {
		t.Fatalf("Dispatch lists %+v for review handoffs after the retry, want exactly one", handoffs)
	}
	if report := handoffs.Items[0]; report.ID != row.HandoffRecord || report.Version != 1 ||
		report.Body != req.Report || report.StepSession != reviewer.session {
		t.Fatalf("Dispatch's review handoff = %+v, want the stored handoff %s at version 1 with the report from %s",
			report, row.HandoffRecord, reviewer.session)
	}
	r.waitSteps("the architect's acceptance to start", func(read stepRecordsRead) error {
		got := read.find("step", 5, 1)
		architect := r.token(claim.RoleArchitect)
		if got.Role != "acceptance" || got.StartedAt == nil || got.EndedAt != nil || got.Agent != string(architect) {
			return fmt.Errorf("acceptance = %+v, want a started step for %s awaiting sign-off", got, architect)
		}
		return nil
	})
}

func TestAGitHubReviewCommentDoesNotMoveTheRound(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()

	submitted := r.d.submitReview(api.ReviewSubmitRequest{
		GrantID:     reviewer.grant(),
		Event:       record.ReviewComment,
		Body:        "The tests cover the new path.",
		PullRequest: &api.ReviewPullRequest{Repo: liveRepo, Number: r.number},
	})
	if submitted.Head != stepRecordsHead {
		t.Fatalf("GitHub review comment %d was posted at %s, want %s", submitted.ReviewID, submitted.Head, stepRecordsHead)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Reviewing {
		t.Fatalf("after the GitHub review comment the issue is %s, want reviewing", got)
	}
	if row := r.phaseOf(claim.RoleReviewer); !row.CompletedAt.IsZero() || row.Decision != nil && row.Decision.State != "" {
		t.Fatalf("after the GitHub review comment the review row is %+v, want no completion or decision", row)
	}
	reviewer.endTurn()
}

// stepRecordsRating is the rating the walk's retro gives the plan (retro).
var stepRecordsRating = record.PlanRating{Rating: 4, Reason: "The plan fit the work."}

// besideTheMerge says whether read lists the merge and the retro of the run as the owner's sign-off
// starts them, in its one transition: the retro ends after the merge started, each starts once the
// acceptance has ended and before the other ends, and the retro's record names rating with its
// reason. The error names the first that does not hold.
func besideTheMerge(read stepRecordsRead, rating record.PlanRating) error {
	acceptance, merge, retro := read.find("step", 5, 1), read.find("merge", 0, 1), read.find("retro", 0, 1)
	for _, got := range []stepRecordRead{acceptance, merge, retro} {
		if got.StartedAt == nil || got.EndedAt == nil {
			return fmt.Errorf("the %s record of step %d started %v and ended %v, want both", got.Kind, got.Step, got.StartedAt, got.EndedAt)
		}
	}
	// A start is written to the microsecond (workflow's startStep), and the end before it to the
	// nanosecond.
	signedOff := acceptance.EndedAt.Truncate(time.Microsecond)
	switch {
	case !retro.EndedAt.After(*merge.StartedAt):
		return fmt.Errorf("the retro ended at %s, before the merge started at %s: the merge waited for the retro", retro.EndedAt, merge.StartedAt)
	case merge.StartedAt.Before(signedOff) || retro.StartedAt.Before(signedOff):
		return fmt.Errorf("the merge started at %s and the retro at %s, before the acceptance ended at %s", merge.StartedAt, retro.StartedAt, acceptance.EndedAt)
	case !retro.StartedAt.Before(*merge.EndedAt):
		return fmt.Errorf("the retro started at %s, once the merge had ended at %s, want it started beside the merge", retro.StartedAt, merge.EndedAt)
	case retro.Rating == nil || retro.RatingReason == nil || *retro.Rating != rating.Rating || *retro.RatingReason != rating.Reason:
		return fmt.Errorf("the retro's record names the rating %v with the reason %v, want %d %q", retro.Rating, retro.RatingReason, rating.Rating, rating.Reason)
	}
	return nil
}

func TestReviewAndSignOffWaitForDispatchButRetroDoesNot(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.reviewAcrossDispatchOutage()
	r.dispatch.stop()
	architect := r.worker(claim.RoleArchitect)
	architect.ownTurn()
	status, body := r.d.request(http.MethodPost, "/legion/v1/signoff", map[string]any{"grantId": architect.grant(), "issue": r.key}, false)
	if status != http.StatusBadGateway || !strings.Contains(string(body), `"DISPATCH_FAILED"`) {
		t.Fatalf("the architect's sign-off of %s while Dispatch is stopped = %d %s, want 502 DISPATCH_FAILED", r.key, status, body)
	}
	if got := recordOf(t, r.st.Pool(), record.NewStore(), r.key).Phase; got != phase.Accepting {
		t.Fatalf("%s after the refused sign-off stands at %s, want accepting: nothing is recorded", r.key, got)
	}
	r.dispatch.start()
	r.accept()
	r.dispatch.stop()
	r.retro()

	t.Run("control", func(t *testing.T) {
		if unfinished := r.unfinishedRows(record.OutboxKindStepRecord); unfinished == 0 {
			t.Fatal("the outbox holds no unfinished step record of the issue while Dispatch is stopped: either Dispatch took each record (no outage) or the daemon wrote none")
		}
		if _, err := r.readSteps(); err == nil {
			t.Fatal("GET steps answered while Dispatch is stopped, so the walk rode through no outage")
		}
	})

	r.dispatch.start()
	r.merge()
	want := stepRecordsSeven
	// A row Dispatch refused while it was stopped waits out its backoff, at most
	// fault.BackoffMost, before it runs again, and the sweep finds a lease that lapsed within one
	// more lease.
	within := fault.BackoffMost + outboxLease
	started := time.Now()
	if !testwait.Holds(within, time.Second, func() bool { got, err := r.readSteps(); return err == nil && stepsHold(got, want) == nil }) {
		got, err := r.readSteps()
		t.Fatalf("within %s of Dispatch's start the issue's steps read %+v (%v), and the assertion says: %v", within, got, err, stepsHold(got, want))
	}
	t.Logf("the seven records reached Dispatch %s after its start", time.Since(started).Round(time.Second))
}

func (r *stepRecordsRig) reviewAcrossDispatchOutage() {
	t := r.t
	t.Helper()
	reviewer := r.worker(claim.RoleReviewer)
	reviewer.take()
	req := reviewCompletion("approve", stepRecordsHead)
	req.Report = reviewHandoffReport(r.key, reviewer.session, req)
	r.dispatch.stop()
	if status, body := r.complete(reviewer, req); status != http.StatusBadGateway || !strings.Contains(body, `"DISPATCH_WRITE_FAILED"`) {
		t.Fatalf("review completion with Dispatch stopped = %d %s, want 502 DISPATCH_WRITE_FAILED", status, body)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Reviewing {
		t.Fatalf("after the refused review completion %s stands at %s, want reviewing", r.key, got)
	}
	r.dispatch.start()
	r.finish(reviewer, "review", req, phase.Accepting)
}

// The daemon restarts in the middle of a step. It stops while the issue is in
// testing, with the tester at work, and boots again on the same store and the same Dispatch; each
// pane outlives the daemon, as a tmux pane does, and its shim connects to the new daemon with the
// boot token it holds. The tester answers again and completes, the walk ends at done, and the read
// holds exactly one record of testing for that run, ended, under the id its start wrote.
func TestTheDaemonRestartsInTheMiddleOfAStep(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	tester := r.worker(claim.RoleTester)
	tester.take()
	var started stepRecordsRead
	r.waitSteps("the start of testing", func(got stepRecordsRead) error {
		started = got
		if found := got.find("step", 3, 1); found.ID == "" || found.StartedAt == nil {
			return errors.New("no started record of step 3 attempt 1")
		}
		return nil
	})
	r.restart()
	// A restarted daemon knows no model until the agent answers again (supervise.StreamAnswered).
	tester.ownTurn()
	r.finish(tester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("approve", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()
	var read stepRecordsRead
	r.waitSteps("the seven records of the walk across the restart", func(got stepRecordsRead) error { read = got; return stepsHold(got, stepRecordsSeven) })
	if before, after := started.find("step", 3, 1), read.find("step", 3, 1); before.ID != after.ID {
		t.Fatalf("the testing record read after the restart is %s, want the one its start wrote before it, %s", after.ID, before.ID)
	}
}

// stepRecordsSeven is the seven records of a walk whose first review approves.
var stepRecordsSeven = []stepWant{
	{kind: "step", step: 1, attempt: 1, role: "planner", typ: "planning", result: "passed"},
	{kind: "step", step: 2, attempt: 1, role: "implementer", typ: "implementation", result: "passed"},
	{kind: "step", step: 3, attempt: 1, role: "tester", typ: "testing", result: "passed"},
	{kind: "step", step: 4, attempt: 1, role: "reviewer", typ: "review", result: "passed"},
	{kind: "step", step: 5, attempt: 1, role: "acceptance", typ: "review", result: "passed"},
	{kind: "merge", step: 0, attempt: 1, role: "merger", result: "passed"},
	{kind: "retro", step: 0, attempt: 1, role: "implementer", result: "passed"},
}

// A rollback of this release and its roll forward, through the whole daemon and the store it
// left. The walk stops with Dispatch down and the review sent back, so the implementer's second
// run is open and the outbox holds the issue's step records and its other writes unsent, beside a
// count of starts of each step that ran. With the daemon stopped, the operator's ways back run,
// in reverse version order for this fresh, version-ordered fixture (rollBackAboveTheStepKey).
// Each block is held to the complete run rows it receives. The step-commit block removes only
// its four documented commit fields; the stored-run block folds the rows to the latest run of
// each place. Their exact before/after assertions run at those blocks. The phase-key and
// step-record rollbacks then keep every queued row and folded start. Plan roles' rollback waits
// until the current-record reads finish, because they still need phases.reviewed_heads.
// It runs before the owner-plan rollback, whose issue_plans table plan_roles references.
// The older daemon's shape is then rebooted and the newer image re-applies the removed migrations.
// The interrupted implementer keeps its original record and stopped moment, and each tester run
// its own record.
func TestARollbackAndItsRollForwardKeepEveryRecordOfTheWalk(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	r.plan()
	r.implement()
	r.test()
	r.heldOutbox.hold(r.key, record.OutboxKindStepRecord)
	r.heldOutbox.hold(r.key, record.OutboxKindDispatchStatus)
	r.review("changes", phase.Implementing)
	r.dispatch.stop()
	// The implementer's second run: its pane holds the task the review sent back, and no turn of it
	// reaches this release.
	implementer := r.worker(claim.RoleImplementer)
	implementer.receive()
	r.d.stop()

	starts := r.storeRows(stepRecordsStartRows)
	var stepRows, otherRows int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) filter (where kind = $1), count(*) filter (where kind <> $1) from outbox`,
		string(record.OutboxKindStepRecord)).Scan(&stepRows, &otherRows); err != nil {
		t.Fatalf("count the outbox's rows: %v", err)
	}
	if stepRows == 0 || otherRows == 0 || !slices.ContainsFunc(starts, func(row string) bool {
		return strings.Contains(row, `"place":2`) && strings.Contains(row, `"starts":2`) && strings.Contains(row, `"run":"open"`)
	}) {
		t.Fatalf("at the rollback the outbox holds %d step records and %d other rows and step_starts holds %q; want both kinds of row unsent and implementing's second start open, or the way back runs over nothing it could lose",
			stepRows, otherRows, starts)
	}
	var tasks int
	if err := r.st.Pool().QueryRow(context.Background(), `select count(*) from plan_tasks where issue = $1`, r.key).Scan(&tasks); err != nil || tasks != 1 {
		t.Fatalf("at the rollback %s holds %d plan tasks (%v), want its one task default: a way back that drops nothing proves nothing", r.key, tasks, err)
	}
	// The plan-role columns remain until the current-record reads finish below.
	starts = r.rollBackAboveTheStepKey(starts)
	expectedStarts := stepStartRows(t, starts)
	outbox := r.storeRows(stepRecordsOutboxRows)
	r.rollBackStepKey()
	r.rollBackStepRecords()
	// The way back keeps the moment of the rollback beside the issue's witness, and the roll forward
	// writes it as the end of a run the earlier release ended (step_starts_rollback.taken_at).
	var rolledBackAt time.Time
	if err := r.st.Pool().QueryRow(context.Background(), `select taken_at from step_starts_rollback where issue = $1`, r.key).Scan(&rolledBackAt); err != nil {
		t.Fatalf("read the moment the way back kept for %s: %v", r.key, err)
	}
	if after := r.storeRows(stepRecordsOutboxRows); !slices.Equal(after, outbox) {
		t.Fatalf("the way back changed the outbox:\nbefore %q\nafter  %q", outbox, after)
	}
	afterStarts := stepStartRows(t, r.storeRows(stepRecordsStartRows))
	for i, row := range afterStarts {
		for _, key := range []string{"start_commit", "end_commit"} {
			if _, present := row[key]; present {
				t.Fatalf("start %d still holds %s after the step-commits way back: %+v", i, key, row)
			}
		}
		start, ok := row["record"].(map[string]any)
		if !ok {
			t.Fatalf("start %d holds no start record after the step-commits way back: %+v", i, row)
		}
		for _, key := range []string{"startCommit", "endCommit"} {
			if _, present := start[key]; present {
				t.Fatalf("start %d still holds record.%s after the step-commits way back: %+v", i, key, row)
			}
		}
	}
	if !reflect.DeepEqual(afterStarts, expectedStarts) {
		t.Fatalf("the way back changed step_starts beyond its four commit fields:\nwant %+v\nafter %+v", expectedStarts, afterStarts)
	}

	// The earlier release: the implementer works that task and completes, which ends its turn,
	// moves the issue to testing, clears the tester's last handoff and raises the tester's entry,
	// whose run it starts and counts nowhere. That release keeps a phase worker's entry on its
	// phases row, so the read of the row here is of that release's write: the step runs' way back
	// above copied the entry the tester's run raised back onto the row, and the roll forward takes
	// each run's entry from the row of its step again (store migration 20261207052831).
	testerRow := r.phaseOf(claim.RoleTester)
	if testerRow.CompletedAt.IsZero() || testerRow.HandoffRecord == "" {
		t.Fatalf("at the rollback the tester's row is %+v, want its first round completed: a clear of nothing proves nothing", testerRow)
	}
	implementer.endTurnUnseen()
	earlierStart := time.Now().UTC().Truncate(time.Millisecond)
	r.exec(`update issues set phase = 'testing' where key = $1`, r.key)
	r.exec(`update phases set handoff_commit = '', handoff_record = '', handoff_version = 0, verdict = '', summary = '', decision = null,
		completed_at = $3, entry = entry + 1, entry_raised_at = $2 where issue = $1 and role = 'tester'`, r.key, earlierStart, time.Time{})
	// A transition into testing clears the handoff the tester reported for its last round
	// (workflow's clearHandoff, which empties what its phaseHandoff lists) before it raises the
	// tester's entry, so the new entry reads as not completed; the claim and the rounds stand.
	if got := r.phaseOf(claim.RoleTester); got.HandoffCommit != "" || got.HandoffRecord != "" || got.HandoffVersion != 0 ||
		got.Verdict != "" || got.Summary != "" || got.Decision != nil || !got.CompletedAt.IsZero() ||
		got.Claim != testerRow.Claim || got.Pass != testerRow.Pass ||
		got.Entry != testerRow.Entry+1 || !got.EntryRaisedAt.Equal(earlierStart) {
		t.Fatalf("the tester's row the earlier release moved into testing is %+v, want its last round's handoff cleared and its entry raised at %s, the rest of %+v kept",
			got, earlierStart, testerRow)
	}
	// The ways back of the handoff report's, the plan roles' and the plan's migrations drop columns
	// this release's read of a phases row names, so they run once the reads above are done; the
	// earlier release's writes name neither those columns nor the plan's tables, so the store is the
	// same as had they run first. The handoff report's runs first, as the newest of them; then plan
	// roles': plan_roles has a foreign key to issue_plans, which rollBackOwnersPlans drops.
	r.rollBackHandoffReport()
	r.rollBackPlanRoles()
	r.rollBackOwnersPlans()
	var left *string
	if err := r.st.Pool().QueryRow(context.Background(), `select to_regclass('plan_tasks')::text`).Scan(&left); err != nil || left != nil {
		t.Fatalf("after the way back of the owner's plan the store holds the table %v (%v), want none", left, err)
	}
	r.dispatch.start()
	r.heldOutbox.release(r.key)
	r.reboot()
	if err := r.st.Pool().QueryRow(context.Background(), `select to_regclass('outbox_kinds')::text`).Scan(&left); err != nil || left != nil {
		t.Fatalf("after reapplication the retired SQL kind catalog is %v (%v), want no table: kinds come from the decoder's constants", left, err)
	}
	// With no plan rows the run walks today's line, phase.Order, whose sign-off moves the issue into
	// its retro.
	r.onTodaysLine(true)
	// No delivery of the earlier release stands in the store, so the tester's claim still serves
	// the entry it confirmed before the rollback, and the boot's admission sends it the task of the
	// entry its run names, which the roll forward took from the row the earlier release raised
	// (workflow's SendOwedEntry), which the tester works. That send starts no run: only a raise of
	// the entry does (workflow's enter).
	tester := r.worker(claim.RoleTester)
	tester.take()
	r.finish(tester, "test", testCompletion(stepRecordsHead), phase.Reviewing)
	r.review("approve", phase.Accepting)
	r.accept()
	r.retro()
	r.merge()

	// The roll forward wrote the end of the implementer's run open at the rollback: no agent was
	// read for that run, so its record names the implementer's claim and no session and no model.
	want := slices.Clone(stepRecordsTen)
	want[2].result, want[2].owner = "stopped", &stepOwner{agent: string(r.token(claim.RoleImplementer))}
	var read stepRecordsRead
	r.waitSteps("the walk's records across the rollback", func(got stepRecordsRead) error { read = got; return stepsHold(got, want) })
	id := func(step int, count int64) string {
		return workflow.StepID(r.key, 1, record.StepPlace{Task: "default", Kind: "step", Place: step}, count)
	}
	if ended := read.find("step", 2, 2); ended.ID != id(2, 2) || ended.EndedAt == nil || !ended.EndedAt.Equal(rolledBackAt) {
		t.Fatalf("the implementer's run open at the rollback reads %+v (ended %v), want the record %s its start wrote, the implementer's, stopped at the moment the way back kept, %s",
			ended, ended.EndedAt, id(2, 2), rolledBackAt)
	}
	if counted := read.find("step", 3, 1); counted.ID != id(3, 1) {
		t.Fatalf("the tester's run this release counted reads %+v, want its own record %s", counted, id(3, 1))
	}
	if earlier := read.find("step", 3, 2); earlier.ID != id(3, 2) || earlier.Agent != string(r.token(claim.RoleTester)) ||
		!earlier.StartedAt.Equal(earlierStart) {
		t.Fatalf("the tester's run the earlier release started reads %+v (started %v), want the record %s of the next count, the tester's, started at %s",
			earlier, earlier.StartedAt, id(3, 2), earlierStart)
	}
}

const (
	// stepRecordsOutboxRows is every row of the daemon's outbox, whole, in its order.
	stepRecordsOutboxRows = `select row_to_json(o)::text from outbox o order by id`
	// stepRecordsStartRows is every row of step_starts, whole, in its key's order.
	stepRecordsStartRows = `select row_to_json(s)::text from step_starts s order by issue, task, kind, place, starts`
	// stepRecordsStartColumns is every step_starts column in name order.
	stepRecordsStartColumns = `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'step_starts' order by column_name`
)

// stepStartRows decodes whole step_starts snapshots without rounding any JSON numbers. Comparing
// these rows keeps every field, including unknown fields, while allowing the rollback's four
// documented commit-field removals to be applied only to the saved pre-rollback snapshot.
func stepStartRows(t *testing.T, rows []string) []map[string]any {
	t.Helper()
	starts := make([]map[string]any, len(rows))
	for i, row := range rows {
		decoder := json.NewDecoder(strings.NewReader(row))
		decoder.UseNumber()
		if err := decoder.Decode(&starts[i]); err != nil {
			t.Fatalf("decode step_starts row %d: %v", i, err)
		}
	}
	return starts
}

// storeRows is each row query answers on the daemon's store, as text.
func (r *stepRecordsRig) storeRows(query string) []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(context.Background(), query)
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	all, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("%s: %v", query, err)
	}
	return all
}

// exec runs one statement with args on the daemon's store, as the earlier release's writes land.
func (r *stepRecordsRig) exec(statement string, args ...any) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(context.Background(), statement, args...); err != nil {
		r.t.Fatalf("%s: %v", statement, err)
	}
}

// phaseOf is the phases row of role on the walk's issue, as the store holds it.
func (r *stepRecordsRig) phaseOf(role claim.Role) record.PhaseRow {
	r.t.Helper()
	ctx := context.Background()
	var rows []record.PhaseRow
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		rows, err = r.records.Phases(ctx, tx, r.key)
		return err
	}); err != nil {
		r.t.Fatalf("read the phases of %s: %v", r.key, err)
	}
	for _, row := range rows {
		if row.Role == role {
			return row
		}
	}
	r.t.Fatalf("%s has no phases row of %s", r.key, role)
	return record.PhaseRow{}
}

// rollBackStepRecords runs the way back the roll forward's migration carries in its header
// (migrations.WayBack), as an operator runs it with the daemon stopped.
func (r *stepRecordsRig) rollBackStepRecords() {
	r.t.Helper()
	block, err := migrations.WayBack(migrations.StepRecordsRollForward)
	if err != nil {
		r.t.Fatalf("read the way back of the roll forward: %v", err)
	}
	r.exec(block)
}

// rollBackHandoffReport runs the way back of 20261217084902_phase_handoff_report
// (handoffReportMigration) after the current-record reads finish: it drops phases.handoff_report
// and phases.handoff_session, which this release's read of a phases row names, and adds
// last_handoff again. It runs before rollBackPlanRoles, as a rollback runs the newer way back first.
func (r *stepRecordsRig) rollBackHandoffReport() {
	r.t.Helper()
	r.exec(headerWayBack(r.t, handoffReportMigration))
}

// rollBackPlanRoles removes plan_roles and phases.reviewed_heads after the current-record reads
// finish and before rollBackOwnersPlans drops issue_plans, which plan_roles references.
// Deleting its migration row makes the roll forward recreate the table and column.
func (r *stepRecordsRig) rollBackPlanRoles() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, planRolesMigration))
}

// rollBackAboveTheStepKey runs the shared migration chain above the key of a phases row by its
// step, with only the handoff report and plan roles deferred to rollBackHandoffReport and
// rollBackPlanRoles for the current-record reads.
// Other blocks keep the order migrations.WaysBackAbove gives them, and none is omitted.
// Project-scoped blocks run for the rig's project; global blocks run once.
//
// Each block must preserve step_starts unless it drops a column. A dropped column changes each
// row's row_to_json text and may remove that release's keys from step_starts.record, so the rows
// are read again then and every later block is held to those rows. A block that changes the rows
// without dropping a column fails with the block and the rows before and after it.
func (r *stepRecordsRig) rollBackAboveTheStepKey(starts []string) []string {
	r.t.Helper()
	stepKey := r.migrationEnding(phaseStepKeyMigration)
	commits, runs := wayBackOf(r.t, "_step_commits.up.sql"), wayBackOf(r.t, "_step_runs.up.sql")
	columns := r.storeRows(stepRecordsStartColumns)
	apply := func(block string) error {
		before := starts
		var withoutCommits []map[string]any
		if block == commits {
			withoutCommits = stepStartRows(r.t, before)
			for i, row := range withoutCommits {
				for _, key := range []string{"start_commit", "end_commit"} {
					if _, present := row[key]; !present {
						r.t.Fatalf("start %d lacks %s before the step-commits way back: %s", i, key, before[i])
					}
					delete(row, key)
				}
				start, ok := row["record"].(map[string]any)
				if !ok {
					r.t.Fatalf("start %d holds no kept record: %s", i, before[i])
				}
				if _, present := start["startCommit"]; !present {
					r.t.Fatalf("start %d lacks record.startCommit before its way back: %s", i, before[i])
				}
				delete(start, "startCommit")
				delete(start, "endCommit")
			}
		}
		if block == runs {
			if got, want := r.storeRows(`select version::text from schema_version
				where version in (20261210084214, 20261209072212, 20261208231848, 20261207052831, 20261208143936)
				order by version`), []string{"20261207052831"}; !slices.Equal(got, want) {
				r.t.Fatalf("before folding runs the selected versions are %v, want %v: the fresh fixture applied step commits after step runs, so commits are already undone", got, want)
			}
		}
		if _, err := r.st.Pool().Exec(context.Background(), block); err != nil {
			return err
		}
		afterColumns, after := r.storeRows(stepRecordsStartColumns), r.storeRows(stepRecordsStartRows)
		if block == commits && !reflect.DeepEqual(stepStartRows(r.t, after), withoutCommits) {
			r.t.Fatalf("the step-commits way back changed more than its four commit fields:\nwant %+v\nafter %q", withoutCommits, after)
		}
		if block == runs && (len(after) == 0 || len(after) >= len(before)) {
			r.t.Fatalf("the step runs' way back left step_starts %q of %q, want one row per place, fewer than the runs", after, before)
		}
		if !slices.Equal(afterColumns, columns) {
			columns, starts = afterColumns, after
			return nil
		}
		if !slices.Equal(after, starts) {
			return fmt.Errorf("the block changed step_starts and none of its columns:\n%s\nbefore %q\nafter  %q", block, starts, after)
		}
		return nil
	}
	roles, handoffReport := wayBackOf(r.t, planRolesMigration), headerWayBack(r.t, handoffReportMigration)
	testrollback.Run(r.t, stepKey.Version, 0, []string{r.cfg.Project}, func(block string) error {
		if block == roles || block == handoffReport {
			return nil // roles and the handoff report run after the current-record reads finish.
		}
		return apply(block)
	})
	return starts
}

// rollBackStepKey runs the way back of the key of a phases row by its step (phaseStepKeyMigration)
// as an operator runs it with the daemon stopped, before the way back of any older release
// (the last paragraph of the header of 20261203085337_phase_step_key.up.sql): it keeps the row of
// each role with the highest entry and writes the key (issue, role) again. The step records' way
// back reads one row of each role (step_run_witness),
// and the owner's plan's drops step_task and step_place, and the key by step with them: left
// recorded, that key's version would keep the roll forward from writing it again, and every later
// write of a phases row would fail for a conflict target no unique index answers.
func (r *stepRecordsRig) rollBackStepKey() {
	r.t.Helper()
	r.exec(wayBackOf(r.t, phaseStepKeyMigration))
}

// rollBackOwnersPlans runs the way back of the migration that adds the plan rows
// (inFlightPlanMigration) as an operator runs it with the daemon stopped: the transaction that
// ends its header (migrations.WayBack), with <PROJECT> the run's project. A rollback of the
// release whose owner's plan picks the steps to any release before it takes that way back too
// (docs/rollbacks/20261117034837_issue_plans.md, "Rolling back the release whose owner's plan picks the steps"), which drops
// the plan's tables and columns, so the roll forward creates them again empty. The way back of the
// key of a phases row by its step runs before it (rollBackStepKey,
// the last paragraph of its migration's header), since this one drops step_task and step_place,
// and that key with them. The ways back of the later migrations of those tables run too, newest
// first as their migrations' headers give them, before it, but for those above the key by step,
// which run in rollBackAboveTheStepKey, including join reports, or, for the handoff report and
// plan roles, in rollBackHandoffReport and rollBackPlanRoles after the reads.
// This helper first drops plan_steps.together and deletes that migration's version row.
// It then runs the outbox kinds' way back, which restores outbox_kind_check from the table's rows.
// That way back drops the outbox's foreign key to outbox_kinds, then drops the table and deletes
// its version row: that migration stands above the task copies', whose way back writes the check
// again, and run while the outbox kinds' version stayed recorded, that way back would leave the
// check and the foreign key together. Then the task copies', in the header of the one whose name
// ends _task_copies.up.sql, which drops plan_tasks.branch, plan_tasks.join_conflicts and
// plan_branches and deletes its version row; then the name of each step's agent, in the header of
// the one whose name ends _plan_step_agent.up.sql, which drops plan_steps.agent and deletes its
// version row; and then the givers of a plan version's, in the header of the one whose name ends
// _plan_earlier_givers.up.sql. So the roll forward adds their columns and table again to the
// tables it creates, which this release reads, and puts the outbox kinds' table and foreign key
// back: left standing, a version row would keep its migration from running again, and every read
// of the plan rows would fail.
func (r *stepRecordsRig) rollBackOwnersPlans() {
	r.t.Helper()
	for _, suffix := range []string{"_plan_step_together.up.sql", "_outbox_kinds.up.sql", "_task_copies.up.sql", "_plan_step_agent.up.sql", "_plan_earlier_givers.up.sql", inFlightPlanMigration} {
		r.exec(strings.ReplaceAll(wayBackOf(r.t, suffix), "<PROJECT>", r.cfg.Project))
	}
}

// migrationEnding is the embedded migration whose name ends with suffix. It fails the test where
// no embedded migration ends so.
func (r *stepRecordsRig) migrationEnding(suffix string) migrations.Migration {
	r.t.Helper()
	all, err := migrations.All()
	if err != nil {
		r.t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return strings.HasSuffix(migration.Name, suffix) })
	if at < 0 {
		r.t.Fatalf("no embedded migration ends %s", suffix)
	}
	return all[at]
}

// phaseStepKeyMigration is the migration that keys a phases row by its step, so a role that
// stands at two steps of a task keeps a row for each; its way back writes the key (issue, role)
// again, which every release before it writes its phases rows by.
const phaseStepKeyMigration = "_phase_step_key.up.sql"

// The record of a member of a tree: a child's acceptance is the work of the child's own architect,
// the owner of its acceptance (record.OwnerClaim), never of an architect above it, so the record of
// its step 5 names that architect, with the session its claim holds and the model that answered it
// last. It is the reviewer's completion, not the architect's presence, that starts the acceptance.
//   - The child's own architect holds its role: a launch an earlier daemon began, which the boot
//     relaunches. It signs the child off through its own route while its last answer waits on its
//     claim's feed (heldRequest), so the record's model is the one its stream read ahead of the
//     request: the request waited for the child architect's stream, which the record names.
//   - The child's own architect was never started, so it holds no role. The record still names it,
//     with no session and no model, since it has no claim to read them from, and the tree's
//     architect, which keeps its sign_off, signs the child off.
func TestAChildsAcceptanceRecordNamesItsOwnArchitect(t *testing.T) {
	t.Parallel()
	acceptance := func(r *stepRecordsRig, child string, agent claim.Token, session, model string) {
		r.t.Helper()
		r.waitStepsOf(child, "the child's acceptance as its own architect's", func(read stepRecordsRead) error {
			got := read.find("step", 5, 1)
			switch {
			case got.ID == "":
				return fmt.Errorf("the read of %s holds no record of step 5: %+v", child, read)
			case got.Role != "acceptance" || got.EndedAt == nil || got.Result != "passed":
				return fmt.Errorf("the acceptance of %s is %+v, want role acceptance, ended passed", child, got)
			case got.Agent != string(agent) || got.Session != session || got.Model != model:
				return fmt.Errorf("the acceptance of %s names agent %q, session %q and model %q; want %s, %s and %s", child, got.Agent, got.Session, got.Model, agent, session, model)
			}
			return nil
		})
	}
	t.Run("the child's own architect holds its role", func(t *testing.T) {
		r := newStepRecordsRig(t, 1)
		child, _ := r.seedChildInReviewing()
		r.seedChildReviewer(child)
		own := r.tokenOf(child, claim.RoleArchitect)
		if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
			Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleArchitect,
			Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
		}); err != nil {
			t.Fatalf("record the unfinished launch of %s's own architect: %v", child, err)
		}
		writePrompt(t, r.cfg, own)
		r.restart()
		architect := r.workerOf(child, claim.RoleArchitect)
		r.finishChildReview(child, "approve", phase.Accepting)
		architect.model = "stand-in/child-architect-first"
		architect.answer()
		architect.send(shimwire.AgentStart{})
		architect.waitState(supervise.StateWorking)
		if status, body := r.heldRequest(architect, "stand-in/child-architect-second", "/legion/v1/signoff", map[string]any{
			"grantId": architect.grant(), "issue": child,
		}); status != http.StatusOK {
			t.Fatalf("the sign-off of %s by its own architect = %d %s, want 200", child, status, body)
		}
		r.waitPhaseOf(child, phase.Retro)
		acceptance(r, child, own, architect.session, "stand-in/child-architect-second")
	})
	t.Run("the child's own architect was never started", func(t *testing.T) {
		r := newStepRecordsRig(t, 1)
		child := r.childInAccepting()
		if into := r.signOff(child); into != phase.Retro {
			t.Fatalf("the sign-off of %s, which walks the default steps, moved it into %s, want retro", child, into)
		}
		acceptance(r, child, r.tokenOf(child, claim.RoleArchitect), "", "")
	})
}

func (r *stepRecordsRig) childInAccepting() string {
	r.t.Helper()
	child, _ := r.seedChildInReviewing()
	r.seedChildReviewer(child)
	r.restart()
	r.finishChildReview(child, "approve", phase.Accepting)
	return child
}

// A step's record, by the daemon's own wiring: the planner's completion reaches the daemon on its
// HTTP request while the answer its model gave last has been read by the stream and not yet
// decided by the claim's machine (heldRequest). The completion route waits for that machine
// (api.Options.AwaitStream, which serve gives the daemon's awaitStream), so the record of planning
// ends naming the planner's session and that answer's model, not the model of the answer before.
func TestACompletionNamesTheModelItsStreamReadAheadOfIt(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/planner-first"
	planner.take()
	req := api.HandoffCompleteRequest{Summary: "planned"}
	req.Report = r.report(planner.session, "plan")
	req.GrantID = planner.grant()
	if status, body := r.heldRequest(planner, "stand-in/planner-second", "/legion/v1/handoff/complete", req); status != http.StatusOK {
		t.Fatalf("the planner's completion = %d %s, want 200", status, body)
	}
	planner.endTurn()
	r.waitPhase(phase.Implementing)
	r.waitSteps("the end of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.EndedAt == nil || found.Result != "passed":
			return fmt.Errorf("planning reads %+v, want it ended passed", found)
		case found.Session != planner.session || found.Model != "stand-in/planner-second":
			return fmt.Errorf("planning names session %q and model %q; want %q and the model that answered last, stand-in/planner-second",
				found.Session, found.Model, planner.session)
		}
		return nil
	})
}

// The record of the architect's own step: a move back out of accepting ends the acceptance, the
// step of the child's own architect, the owner of its acceptance (record.OwnerClaim), as its
// sign-off does, so its record names the model whose answer the owner's stream read ahead of the
// request, though the claim's machine has not decided that answer yet when the request arrives
// (heldRequest). The child's own architect holds its role: a launch an earlier daemon began, which
// the boot relaunches. It answers with one model and then with another, and the child's
// acceptance ends failed, back at implementing, with its session and the second model.
func TestAnArchitectsMoveBackOutOfAcceptingNamesTheModelThatAnsweredLast(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	child, _ := r.seedChildInReviewing()
	r.seedChildReviewer(child)
	own := r.tokenOf(child, claim.RoleArchitect)
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: own, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s's own architect: %v", child, err)
	}
	writePrompt(t, r.cfg, own)
	r.restart()
	architect := r.workerOf(child, claim.RoleArchitect)
	r.finishChildReview(child, "approve", phase.Accepting)
	architect.model = "stand-in/architect-first"
	architect.answer()
	architect.send(shimwire.AgentStart{})
	architect.waitState(supervise.StateWorking)
	grant := architect.grant()
	if status, body := r.heldRequest(architect, "stand-in/architect-second", "/legion/v1/phase/backward", map[string]any{
		"grantId": grant, "issue": child, "to": "implementing", "reason": "the acceptance found a gap",
	}); status != http.StatusOK {
		t.Fatalf("the move back of %s by its own architect = %d %s, want 200", child, status, body)
	}
	r.waitPhaseOf(child, phase.Implementing)
	r.waitStepsOf(child, "the acceptance the architect moved back", func(read stepRecordsRead) error {
		switch got := read.find("step", 5, 1); {
		case got.ID == "" || got.EndedAt == nil || got.Result != "failed" || got.ReturnedTo == nil || *got.ReturnedTo != 2:
			return fmt.Errorf("the acceptance of %s is %+v, want it ended failed, returned to step 2", child, got)
		case got.Agent != string(own) || got.Session != architect.session || got.Model != "stand-in/architect-second":
			return fmt.Errorf("the acceptance of %s names agent %q, session %q and model %q; want %s, %s and the model that answered last, stand-in/architect-second",
				child, got.Agent, got.Session, got.Model, own, architect.session)
		}
		return nil
	})
}

// heldRequest sends c's request to path, one that ends c's step, while the answer c's model gave
// last waits on the claim's feed, and answers the request's status and body. c's model answers as
// model, which c.model holds from then on, and the feed stops before the machine decides that
// answer (overrides.beforeDecision): the stream has read it, so whatever the stream reads after it
// comes after it, and the machine holds no lock while it waits, so the request reads the claim's
// machine as it reads any live claim's. A hold inside a decision would not do: the request's grant
// check reads the claim (supervise.Machine.Claim), which waits for the decision in flight. The
// request is sent once the answer is held; the hold ends once the daemon says the request began
// its wait for c's machine (overrides.streamWaitBegan), or once the request has answered without
// one; r.waited says which.
func (r *stepRecordsRig) heldRequest(c *stepClaimant, model, path string, body any) (int, []byte) {
	t := r.t
	t.Helper()
	held := &heldAnswer{token: c.token, model: model, reached: make(chan struct{}), release: make(chan struct{})}
	r.held.Store(held)
	release := sync.OnceFunc(func() {
		r.held.Store(nil)
		close(held.release)
	})
	t.Cleanup(release)
	c.model = model
	c.answer()
	select {
	case <-held.reached:
	case <-time.After(stepRecordsWait):
		t.Fatalf("the feed of %s never came to the answer of %s within %s", c.token, model, stepRecordsWait)
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	replies, cancel := replyContext(t)
	t.Cleanup(cancel)
	request, err := http.NewRequestWithContext(replies, http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	for len(r.waits) > 0 {
		<-r.waits
	}
	type answer struct {
		status int
		body   []byte
		err    error
	}
	answered := make(chan answer, 1)
	go func() {
		defer cancel()
		response, err := r.d.client.Do(request)
		if err != nil {
			answered <- answer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- answer{status: response.StatusCode, body: read, err: err}
	}()
	r.waited = false
	deadline := time.After(stepRecordsWait)
	for {
		select {
		case token := <-r.waits:
			if token == c.token {
				r.waited = true
				release()
			}
		case got := <-answered:
			release()
			if got.err != nil {
				t.Fatalf("POST %s: %v", path, got.err)
			}
			return got.status, got.body
		case <-deadline:
			t.Fatalf("POST %s for %s neither began its wait nor answered within %s", path, c.token, stepRecordsWait)
		}
	}
}

// seedChildInReviewing records a child of the walk's root on the pull request after the walk's
// (seedChildOn). It answers the child's key and its pull request's number.
func (r *stepRecordsRig) seedChildInReviewing() (string, int) {
	r.t.Helper()
	number := r.number + 1
	return r.seedChildOn(number, "A child in the walk's tree"), number
}

// The acceptance fixtures boot a worker for the child's open review step; the parent-wait fixture
// only needs the child to stand there.
func (r *stepRecordsRig) seedChildOn(number int, title string) string {
	t := r.t
	t.Helper()
	var created createdIssue
	r.person(http.MethodPost, "/api/v1/issues", map[string]string{"project": r.cfg.Project, "title": title}, http.StatusCreated, &created)
	r.github.open(claim.IssueBranch(created.Key), number)
	parent := r.key
	ctx := context.Background()
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: created.Key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: r.key, Parent: &parent, Project: r.cfg.Project,
			Title: title, Phase: phase.Reviewing, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
			Rank: created.Rank, LastDispatchSeq: created.LastSeq, HandedOver: true,
		}, phase.Reviewing); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, stepRecordsPullRequest(created.Key, number))
	}); err != nil {
		t.Fatalf("seed %s: %v", created.Key, err)
	}
	return created.Key
}

func (r *stepRecordsRig) seedChildReviewer(child string) {
	t := r.t
	t.Helper()
	ctx := t.Context()
	token := r.tokenOf(child, claim.RoleReviewer)
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		_, err := recordtest.SeedEntry(ctx, tx, r.records, child, claim.RoleReviewer,
			record.RunEntry{Entry: 1, Task: "Review the child issue's pull request."}, time.Time{})
		return err
	}); err != nil {
		t.Fatalf("seed the child's open review entry: %v", err)
	}
	if _, err := r.st.AdmitClaim(ctx, supervise.Claim{
		Token: token, Project: r.project, Tree: r.key, Issue: child, Role: claim.RoleReviewer,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
	}); err != nil {
		t.Fatalf("record the unfinished launch of %s: %v", token, err)
	}
	writePrompt(t, r.cfg, token)
}

func (r *stepRecordsRig) finishChildReview(child, verdict string, next phase.Phase) {
	r.t.Helper()
	reviewer := r.workerOf(child, claim.RoleReviewer)
	reviewer.take()
	r.finishOf(child, reviewer, "review", reviewCompletion(verdict, stepRecordsHead), next)
}

// A model whose name holds U+0000 is a name no store can hold: PostgreSQL's text and jsonb, the
// daemon's outbox payload and Dispatch's record among them, refuse that character. The planner's
// model answers with a storable name and then with one holding U+0000, and the planner completes:
// the completion moves the issue on, and the record of planning reaches Dispatch ended, with the
// planner's session and no model, as for an agent that named none. The model that answered first
// did not answer last, so the record does not name it.
func TestAModelHoldingANulIsNotKept(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/first"
	planner.answer()
	planner.model = "stand-in/mo\x00del"
	r.plan()
	r.waitSteps("the end of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.EndedAt == nil || found.Result != "passed":
			return fmt.Errorf("planning reads %+v, want it ended passed", found)
		case found.Session != planner.session || found.Model != "":
			return fmt.Errorf("planning names session %q and model %q, want %q and no model", found.Session, found.Model, planner.session)
		}
		return nil
	})
}

// Whose record is whose: each role's agent answers with a model of its own, and the
// implementer, the tester and the reviewer with another on each later attempt, so a record that
// took another claim's session or model, or an earlier attempt's model, names the wrong one. The
// read names, for each of the walk's ten records, the claim token of its agent, that claim's
// session and the model that answered it last; the merger the merge launches never registers, so
// the merge names its token and no session and no model. A step that runs names no session yet:
// its end names the session and the model together.
func TestEachRecordNamesItsOwnAgentsSessionAndModel(t *testing.T) {
	t.Parallel()
	r := newStepRecordsRig(t, 1)
	planner := r.worker(claim.RolePlanner)
	planner.model = "stand-in/planner"
	planner.take()
	r.waitSteps("the start of planning", func(got stepRecordsRead) error {
		switch found := got.find("step", 1, 1); {
		case found.ID == "" || found.StartedAt == nil:
			return errors.New("no started record of planning")
		case found.Session != "" || found.Model != "":
			return fmt.Errorf("planning, still running, names session %q and model %q, want neither", found.Session, found.Model)
		}
		return nil
	})
	r.finish(planner, "plan", api.HandoffCompleteRequest{Summary: "planned"}, phase.Implementing)
	// answering gives role's agent the model its next answers name.
	answering := func(role claim.Role, model string) { r.worker(role).model = model }
	answering(claim.RoleImplementer, "stand-in/implementer")
	r.implement()
	answering(claim.RoleTester, "stand-in/tester")
	r.test()
	answering(claim.RoleReviewer, "stand-in/reviewer")
	r.review("changes", phase.Implementing)
	answering(claim.RoleImplementer, "stand-in/implementer-2")
	r.implement()
	answering(claim.RoleTester, "stand-in/tester-2")
	r.test()
	answering(claim.RoleReviewer, "stand-in/reviewer-2")
	r.review("approve", phase.Accepting)
	answering(claim.RoleArchitect, "stand-in/architect")
	r.accept()
	answering(claim.RoleImplementer, "stand-in/implementer-3")
	r.retro()
	r.merge()

	own := func(role claim.Role, model string) *stepOwner {
		c := r.claims[r.token(role)]
		return &stepOwner{agent: string(c.token), session: c.session, model: model}
	}
	want := withOwners(t, stepRecordsTen,
		own(claim.RolePlanner, "stand-in/planner"),
		own(claim.RoleImplementer, "stand-in/implementer"),
		own(claim.RoleImplementer, "stand-in/implementer-2"),
		own(claim.RoleTester, "stand-in/tester"),
		own(claim.RoleTester, "stand-in/tester-2"),
		own(claim.RoleReviewer, "stand-in/reviewer"),
		own(claim.RoleReviewer, "stand-in/reviewer-2"),
		own(claim.RoleArchitect, "stand-in/architect"),
		&stepOwner{agent: string(r.token(claim.RoleMerger))},
		own(claim.RoleImplementer, "stand-in/implementer-3"),
	)
	r.waitSteps("the ten records of the walk, each its own agent's", func(got stepRecordsRead) error { return stepsHold(got, want) })
}
