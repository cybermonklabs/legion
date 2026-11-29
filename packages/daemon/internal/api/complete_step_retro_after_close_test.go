package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// closeWithOwnersRetro closes key, a root standing in its retro on the plan `tester` with the
// retro's run 1 open, as the engine's close leaves an owner's retro running (workflow's
// retroAtClose): the issue done, and the retro after its close open on run 1, its agent the owner's
// claim, which the close kept.
func closeWithOwnersRetro(t *testing.T, h *harness, key string, owner claim.Token) {
	t.Helper()
	opened := time.Now().UTC().Truncate(time.Microsecond)
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Phase, issue.Status = phase.Done, "done"
		if err := records.PutIssue(ctx, tx, *issue); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, 1, key, opened.Add(-time.Hour)); err != nil {
			return err
		}
		if err := records.MarkRetroStarted(ctx, tx, key, 1, key, opened.Add(-time.Minute)); err != nil {
			return err
		}
		return records.OpenRetroAfterClose(ctx, tx, key, 1, key, opened, opened.Add(workflow.RetroAfterCloseBound), owner, 0)
	}); err != nil {
		t.Fatalf("close %s with its owner's retro open: %v", key, err)
	}
}

// The owner's report of the retro after its issue's close, R7's report of that retro, is taken on
// the done issue through complete_step: on the plan `tester`, whose retro is the owner's, closed
// with that retro's run 1 open, the owner's report of step 0 with the retro's task and run and a
// rating is one intake.RetroReport of the owner's claim on run 1, and the retro ends, passed by the
// report. Before it, each other report is refused and records nothing: one with no rating
// PLAN_RATING_REQUIRED, one naming a verdict RETRO_VERDICT_UNEXPECTED, one naming another run or
// another step OWNER_STEP_NOT_RUNNING, and one from a claim that is not the owner's NOT_THE_OWNER.
// The same report sent again is answered HANDOFF_ALREADY_RECORDED. The control is the route that
// judges the report on the issue's place alone (record.OwnerStepRuns), as before R7, which refuses
// the owner's rated report OWNER_STEP_NOT_RUNNING, since a done issue runs no step.
func TestTheOwnersRetroAfterACloseIsReportedWithCompleteStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, facts := workflowHarness(t)
	seedIssueAt(t, h, key, phase.Retro)
	seedOwnerPlan(t, h, key, "tester", record.TaskPlace{Kind: record.PlaceRetro})
	startRuns(t, h, key, record.StepPlace{Task: "a", Kind: record.PlaceRetro}, 1)
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	closeWithOwnersRetro(t, h, key, owner.token)
	report := func(step int, run int64, fields map[string]any) map[string]any {
		body := map[string]any{"grantId": owner.grant(t), "issue": key, "step": step, "task": "a", "run": run, "summary": "retro done"}
		for name, value := range fields {
			body[name] = value
		}
		return body
	}
	rated := map[string]any{"planRating": 4, "planReason": "The steps fit the work."}

	refused(t, completeStep(h, report(0, 1, nil)), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
	refused(t, completeStep(h, report(0, 1, map[string]any{"verdict": "pass", "planRating": 4, "planReason": "The steps fit the work."})),
		http.StatusBadRequest, "RETRO_VERDICT_UNEXPECTED")
	refused(t, completeStep(h, report(0, 2, rated)), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	refused(t, completeStep(h, report(1, 1, rated)), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	other := newLiveClaim(t, h, "LEGION-209", claim.RoleArchitect)
	notOwners := report(0, 1, rated)
	notOwners["grantId"] = other.grant(t)
	refused(t, completeStep(h, notOwners), http.StatusForbidden, "NOT_THE_OWNER")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the refused reports recorded %#v, want nothing", got)
	}

	if answer := completeStep(h, report(0, 1, rated)); answer.Code != http.StatusOK {
		t.Fatalf("the owner's rated report of its retro after the close = %d: %s, want it taken", answer.Code, answer.Body)
	}
	got := facts.recorded()
	if len(got) != 1 || got[0] != (intake.RetroReport{Issue: key, Claim: owner.token, Generation: 1, PlanRating: record.PlanRating{Rating: 4, Reason: "The steps fit the work."}}) {
		t.Fatalf("the report recorded %#v, want one retro report of the owner's claim on run 1 with its rating", got)
	}
	var outcome, endedBy string
	if err := h.store.Pool().QueryRow(context.Background(), `select coalesce(outcome, ''), coalesce(ended_by, '') from run_retros where issue = $1 and generation = 1`,
		key).Scan(&outcome, &endedBy); err != nil || outcome != string(record.RetroOutcomePassed) || endedBy != string(record.RetroEndReport) {
		t.Fatalf("the retro after the close ended %q by %q (%v), want passed by the report", outcome, endedBy, err)
	}
	refused(t, completeStep(h, report(0, 1, rated)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
}
