package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// An author wait and its decision round-trip through their writers and every plan reader; nil
// clears the decision to SQL null without ending the wait. This keeps a replay's evidence on
// the task independently of whether its start still waits for commit reads (R24).
// One-site control in plan_tasks.go:
// old: 	tag, err := tx.Exec(ctx, `update plan_tasks set author_decision = $4 where issue = $1 and generation = $2 and task = $3`,
// new: 	tag, err := tx.Exec(ctx, `update plan_tasks set author_decision = coalesce($4, author_decision) where issue = $1 and generation = $2 and task = $3`,
// The clear assertion fails with "a nil authorship decision must clear the stored decision".
func TestAuthorWaitAndDecisionRoundTripThroughEveryPlanReader(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 11, 14, 3, 45, 123456000, time.UTC)
	issue := issueFixture(planIssue)
	v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 1, planOwner, at)
	tasks[0].State = TaskRunning
	tasks[0].Place = TaskPlace{Kind: PlaceStep, Position: 2}
	decision := AuthorDecision{Position: 2, Starts: 3, Candidate: claim.Token("legion-legion-legion-208-reviewer"),
		Fence: "fence-a", DefaultCommit: "default-branch-commit", Verdict: AuthorshipNotAuthor,
		Reason: "claim ran no implementation of the attested tasks", DecidedAt: at.Add(time.Second)}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAuthor, &at))
		must(t, records.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, "a", &decision))
		undecided := decision
		undecided.Verdict = AuthorshipReadNeeded
		if err := records.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, "a", &undecided); err == nil {
			t.Fatal("a screen's read_needed answer must not be recorded as a decision")
		}
	})
	readers := []struct {
		name string
		read func(pgx.Tx) PlanTask
	}{
		{"Plan", func(tx pgx.Tx) PlanTask { return taskOf(t, tx, issue.Key, issue.Generation, "a") }},
		{"PlansOf", func(tx pgx.Tx) PlanTask {
			plans, err := records.PlansOf(ctx, tx, []string{issue.Key})
			must(t, err)
			if plans[issue.Key] == nil || len(plans[issue.Key].Tasks) != 1 {
				t.Fatalf("PlansOf must return the written task: %+v", plans)
			}
			return plans[issue.Key].Tasks[0]
		}},
		{"PlanTasksOf", func(tx pgx.Tx) PlanTask {
			rows, err := records.PlanTasksOf(ctx, tx, issue.Project)
			must(t, err)
			if len(rows) != 1 {
				t.Fatalf("PlanTasksOf must return the written task: %+v", rows)
			}
			return rows[0]
		}},
	}
	for _, reader := range readers {
		inTx(t, st, func(tx pgx.Tx) {
			got := reader.read(tx)
			if got.StepWait != StepWaitAuthor || string(got.StepWait) != "author" || got.StepWaitSince == nil ||
				!got.StepWaitSince.Equal(at) || !reflect.DeepEqual(got.AuthorDecision, &decision) {
				t.Fatalf("%s must retain the author wait and decision: %+v, decision %+v", reader.name, got, got.AuthorDecision)
			}
		})
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.SetAuthorDecision(ctx, tx, issue.Key, issue.Generation, "a", nil))
		got := taskOf(t, tx, issue.Key, issue.Generation, "a")
		var cleared bool
		must(t, tx.QueryRow(ctx, `select author_decision is null from plan_tasks where issue = $1 and generation = $2 and task = 'a'`,
			issue.Key, int64(issue.Generation)).Scan(&cleared))
		if got.AuthorDecision != nil || !cleared {
			t.Fatal("a nil authorship decision must clear the stored decision")
		}
		if got.StepWait != StepWaitAuthor || got.StepWaitSince == nil || !got.StepWaitSince.Equal(at) {
			t.Fatal("clearing a decision must not end its author wait")
		}
	})
}

// A carried run keeps every wait column and every other carried task column, but no authorship
// decision: the next generation decides for its own start (R24). A fresh run keeps neither wait
// nor decision. Neither copy changes the source generation's decision.
// One-site control in plan.go:
// old: 			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs, reruns_stale, null
// new: 			join_unmerged, join_attempt, passed_head, joined_head, joined_inputs, reruns_stale, author_decision
// The carried-decision assertion fails with "a carried run must decide authorship again".
func TestCarryPlanKeepsWaitColumnsButDropsTheAuthorDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 12, 11, 14, 3, 45, 0, time.UTC)
	v, tasks, steps := ownersPlan(planIssue, 1, 1, planOwner, at)
	tasks[0].State = TaskRunning
	tasks[0].Place = TaskPlace{Kind: PlaceStep, Position: 2}
	decision := AuthorDecision{Position: 2, Starts: 4, Candidate: "legion-legion-legion-208-reviewer",
		Fence: "fence-before-carry", DefaultCommit: "main-tip", Verdict: AuthorshipAuthor,
		Reason: "judged commit is in the claim's implementation run", DecidedAt: at}
	start := WaitedStart{StepWaitFrom: phase.Implementing, StartReport: "the implementation is ready",
		StartReason: "the owner requested another read", StartTask: "Read the judged change.", StartMovedBack: true,
		Readmission: &Readmission{Issue: planIssue, Seq: 7}}
	var source PlanTask
	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v, tasks, steps)
		_, err := records.WaitForJoin(ctx, tx, planIssue, 1, "a", at)
		must(t, err)
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "a", StepWaitAuthor, &at))
		must(t, records.KeepWaitedStart(ctx, tx, planIssue, 1, "a", start))
		must(t, records.SetAuthorDecision(ctx, tx, planIssue, 1, "a", &decision))
		source = taskOf(t, tx, planIssue, 1, "a")
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, true))
		got := taskOf(t, tx, planIssue, 2, "a")
		if got.AuthorDecision != nil {
			t.Fatal("a carried run must decide authorship again")
		}
		want := source
		want.Generation, want.ID, want.AuthorDecision = 2, got.ID, nil
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("a carried run must keep every other carried task column: got %+v, want %+v", got, want)
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, false))
		fresh := taskOf(t, tx, planIssue, 3, "a")
		if fresh.AuthorDecision != nil || fresh.StepWait != StepWaitNone || fresh.StepWaitSince != nil ||
			!reflect.DeepEqual(fresh.WaitedStart, WaitedStart{}) || fresh.JoinAttempt != 0 {
			t.Fatalf("a fresh run must keep neither a wait nor a decision: %+v", fresh)
		}
		if got := taskOf(t, tx, planIssue, 1, "a"); !reflect.DeepEqual(got, source) {
			t.Fatalf("a carry must leave the source task and decision unchanged: %+v", got)
		}
	})
}
