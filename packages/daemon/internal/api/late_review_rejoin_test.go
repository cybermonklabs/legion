package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A reviewer's late report tells the worker of the input it failed the report the step carried,
// also where the same step joins the reviewed task again. Task c of LEGION-211 implements nothing,
// needs a and b, and has joined once (attempt 1, at joined-head); its reviewer took its start. A
// person requested changes on c's pull request at joined-head before the reviewer reported, which
// failed a and returned it, so c waits for attestation. The reviewer then reports at joined-head,
// naming a failed: a late review (the core's lateReviewReport), whose late_review effect carries
// the reviewer's report to a's implementer.
//
// Where a passed again before that report, c's join is ready, so the step's settle joins c again
// and clears its reviewer's row (rejoinAttester, rejoinedRow) before the runner carries the late
// review. The completion is taken: the reviewer's row is completed as the rejoin leaves it, c waits
// for its join at attempt 2, and a's implementer is told the report. The control is the same report
// before a passed again: c keeps waiting for attestation and its reviewer's row keeps the report.
// In both, the message carries the test's own data unchanged: the reviewer's whole report body,
// the review's reason, the summary, the reviewer's session and the head.
//
// The faults it catches: a runner that reads the report back from the reviewer's row, which finds
// the cleared row, fails the apply and answers every retry 500 FACT_APPLY_FAILED; and one that
// rebuilds the report from the report the step applied, which holds no review decision, so the
// message loses the review's reason.
func TestALateReviewWhoseStepJoinsItsTaskAgainTellsTheReportTheStepCarried(t *testing.T) {
	const key = "LEGION-211"
	for _, tc := range []struct {
		name        string
		passedAgain bool
	}{
		{name: "a passed again: the step joins c again", passedAgain: true},
		{name: "control: a not passed again, c keeps waiting", passedAgain: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
			lateReviewOfReturnedInput(t, h, key, tc.passedAgain)
			req.FailedTasks, req.GrantID = []string{"a"}, reviewer.grant(t)
			completion(t, h.complete(req))
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the reviewer's completion keys = %v, want the one completion", keys)
			}

			told := capPrompts(t, h, key)
			if len(told) != 1 || told[0].Claim != "legion-legion-legion-211-implementer-a" || told[0].Role != claim.RoleImplementer {
				t.Fatalf("the prompts queued = %+v, want one, to a's implementer", told)
			}
			// "fix a" is the review's request for changes: its presence shows the late review sent it.
			for _, mark := range []string{req.Report, "fix a", "joined-head", "A failed; B passed"} {
				if !strings.Contains(told[0].Body, mark) {
					t.Errorf("a's implementer is told %q, want %q in it unchanged", told[0].Body, mark)
				}
			}
			// The session is told twice: in the reviewer's report body and as the session the report
			// was written for.
			if strings.Count(told[0].Body, reviewer.session) < 2 {
				t.Errorf("a's implementer is told %q, want the reviewer's session %q in it twice", told[0].Body, reviewer.session)
			}

			c, row := lateReviewedTask(t, h, key)
			if row.CompletedAt.IsZero() || c.State != record.TaskRunning || c.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 1}) {
				t.Fatalf("c = %+v with its reviewer's row %+v, want c running at its step and the row completed", c, row)
			}
			switch {
			case tc.passedAgain && (c.StepWait != record.StepWaitJoin || c.JoinAttempt != 2 || row.HandoffRecord != "" || row.HandoffCommit != "" || row.Decision != nil):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c joined again at attempt 2 and the row cleared to its completion", c, row)
			case !tc.passedAgain && (c.StepWait != record.StepWaitAttestation || c.JoinAttempt != 1 || row.HandoffRecord != "handoff-LEGION-211-review-v1" ||
				row.HandoffCommit != "joined-head" || row.Decision == nil || row.Decision.State != "changes_requested"):
				t.Fatalf("c = %+v with its reviewer's row %+v, want c waiting for attestation at attempt 1 and the row holding the report", c, row)
			}

			// The same completion sent again changes nothing. Where the step joined c again, the
			// rejoin raised c's pass, which the completion's key names, so the retry reaches the
			// route's wait fence: its answer must say the first completion stands, not that the
			// report was lost. In the control the key is the first's: already recorded.
			req.GrantID = reviewer.grant(t)
			retry := h.complete(req)
			if tc.passedAgain {
				says := refused(t, retry, http.StatusConflict, "ATTESTATION_WAITING")
				if !strings.Contains(says, "stands") || !strings.Contains(says, "recorded nothing") || strings.Contains(says, "nothing was recorded") {
					t.Fatalf("the retry after the rejoin is told %q, want the run's earlier completion standing and this call recording nothing", says)
				}
			} else {
				refused(t, retry, http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
			}
			if keys := completionKeys(t, h, key); len(keys) != 1 {
				t.Fatalf("the completion keys after the retry = %v, want the first alone", keys)
			}
			if again := capPrompts(t, h, key); len(again) != 1 {
				t.Fatalf("the prompts after the retry = %+v, want the first alone", again)
			}
		})
	}
}

// A completion of a step that waits for its gate, with no completion of its run before it, keeps
// the route's words for a waiting step: nothing was recorded. Task c waits for attestation, and its
// reviewer reports at a head no request for changes names, so the report is no late review. It is
// the control of the words a step joined again answers (the test above).
func TestACompletionOfAStepWaitingForItsGateIsRefusedInTheWaitingWords(t *testing.T) {
	const key = "LEGION-211"
	h, _, reviewer, req := attestationHandoffFixture(t, claim.RoleReviewer, nil)
	lateReviewOfReturnedInput(t, h, key, false)
	req.Commit, req.FailedTasks, req.GrantID = "another-head", []string{"a"}, reviewer.grant(t)
	refusedSaying(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING",
		"this step waits for its inputs or its gate and accepts no completion; nothing was recorded")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("a refused completion spent the completion keys %v", keys)
	}
}

// A run that has sent nothing and whose step was joined again while it worked is not told that a
// completion of its run stands. Task c joined once (attempt 1) and its tester took its start; then
// input a passes again at a new head, so the core's settle joins c again while the tester still
// works (settleAttestations: running, no wait, join not current, so rejoinAttester), and the join
// carrier writes the join wait at attempt 2 (record.WaitForJoin). The tester's first completion
// is refused at the join wait with the words for a run that has recorded nothing. It is the
// control of the join words a late review's retry answers (the first test above).
//
// The fault it catches: a fence that picks the join words for every join wait, which tells a
// worker that never completed that its completion stands.
func TestAFirstCompletionAfterAMidRunRejoinIsNotToldItStands(t *testing.T) {
	const key = "LEGION-211"
	h, _, tester, req := attestationHandoffFixture(t, claim.RoleTester, nil)
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		// The fixture has already ended c's first join. A's new pass makes that join stale.
		if err := records.PassStep(ctx, tx, key, 1, "a", "source-a2", true); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, key, 1, "c", record.ReturnCounts{Pass: 1}); err != nil {
			return err
		}
		attempt, err := records.WaitForJoin(ctx, tx, key, 1, "c", now)
		if err == nil && attempt != 2 {
			t.Fatalf("setup: the rejoin's attempt = %d, want 2", attempt)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("setup: completion keys %v, want none: the tester never completed", keys)
	}
	req.FailedTasks, req.GrantID = []string{"a"}, tester.grant(t)
	says := refused(t, h.complete(req), http.StatusConflict, "ATTESTATION_WAITING")
	if keys := completionKeys(t, h, key); len(keys) != 0 {
		t.Fatalf("the refused completion spent the completion keys %v", keys)
	}
	if strings.Contains(says, "stands") {
		t.Fatalf("a run with no completion recorded is told %q: no completion of its run stands", says)
	}
}

// lateReviewOfReturnedInput makes attestationHandoffFixture's reviewer case the stand of a late
// review: c joined once (attempt 1) and waits for attestation, since a person requested changes
// at joined-head (body "fix a") before the reviewer reported, which failed a at c's step, entry 1,
// and returned it. Where passedAgain, a passed again at source-a2; else a runs its implementation
// step again.
func lateReviewOfReturnedInput(t *testing.T, h *harness, key string, passedAgain bool) {
	t.Helper()
	records := record.NewStore()
	now := time.Now()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1,
			Decision: &record.ReviewDecision{State: "changes_requested", Head: "joined-head", Body: "fix a"}}); err != nil {
			return err
		}
		// The fixture already joined c at attempt 1, the attempt this failure belongs to.
		if err := records.PutAttestation(ctx, tx, record.Attestation{Issue: key, Generation: 1, Task: "a", Attester: "c", Position: 1, Entry: 1,
			Attempt: 1, SourceHead: "source-a", ReadHead: "joined-head", Verdict: "fail"}); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, key, 1, "c", record.StepWaitAttestation, &now); err != nil {
			return err
		}
		if err := records.PutReturnCounts(ctx, tx, key, 1, "a", record.ReturnCounts{Pass: 1}); err != nil {
			return err
		}
		if passedAgain {
			return records.PassStep(ctx, tx, key, 1, "a", "source-a2", true)
		}
		return records.MoveTask(ctx, tx, storedTaskID(t, tx, records, key, 1, "a"), record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning)
	}); err != nil {
		t.Fatal(err)
	}
}

// capPrompts is each prompt the outbox holds for key, in order.
func capPrompts(t *testing.T, h *harness, key string) []record.CapPrompt {
	t.Helper()
	rows, err := h.store.Pool().Query(context.Background(), `select payload->>'claim', payload->>'role', payload->>'body' from outbox
		where issue = $1 and kind = $2 order by id`, key, string(record.OutboxKindCapPrompt))
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	prompts, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.CapPrompt, error) {
		var p record.CapPrompt
		err := row.Scan(&p.Claim, &p.Role, &p.Body)
		return p, err
	})
	if err != nil {
		t.Fatalf("read the prompts of %s: %v", key, err)
	}
	return prompts
}

// lateReviewedTask is task c of key's plan at generation 1 and its reviewer's row at step 1.
func lateReviewedTask(t *testing.T, h *harness, key string) (record.PlanTask, record.PhaseRow) {
	t.Helper()
	var c record.PlanTask
	var row record.PhaseRow
	records := record.NewStore()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		var ok bool
		if c, ok = stored.TaskOf("c"); !ok {
			t.Fatalf("the plan of %s holds no task c", key)
		}
		rows, err := records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		for _, r := range rows {
			if r.Role == claim.RoleReviewer && r.StepTask == "c" && r.StepPlace == 1 {
				row = r
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return c, row
}
