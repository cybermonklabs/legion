package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// closeWithOwnersRetro closes key, a root standing in its retro on the plan `tester` with its
// retro's run open under the owner's claim, as the engine's close leaves an owner's retro running:
// the issue done, and the retro after its close open on the issue's run, its agent the owner's
// claim, which the close kept (seedRetroAfterClose). It answers the run.
func closeWithOwnersRetro(t *testing.T, h *harness, key string, owner claim.Token) uint64 {
	t.Helper()
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		issue, err := records.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		issue.Phase, issue.Status = phase.Done, "done"
		// PutIssue writes no phase: PutStanding is the one write of it, as the workflow's writer
		// makes it.
		if err := records.PutIssue(ctx, tx, *issue); err != nil {
			return err
		}
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Done})
	}); err != nil {
		t.Fatalf("close %s: %v", key, err)
	}
	return seedRetroAfterClose(t, h, key, owner)
}

// The owner's report of the retro after its issue's close is taken on the done issue through
// complete_step: on the plan `tester`, whose retro is the owner's, closed with that retro's run
// open, the owner's report of step 0 with the retro's task and run and a rating is one
// intake.RetroReport of the owner's claim on that run, and the retro ends, passed by the report.
// Before it, each other report is refused and records nothing: one with no rating
// PLAN_RATING_REQUIRED, one naming a verdict RETRO_VERDICT_UNEXPECTED, one naming another run or
// another step OWNER_STEP_NOT_RUNNING, and one from a claim that is not the owner's NOT_THE_OWNER.
// The same report sent again, once the report ended the retro, is the same event of the issue and
// the run, as a plugin sends it again when the answer to it was lost: it is answered
// HANDOFF_ALREADY_RECORDED, records no second fact and leaves the retro's row as the report ended
// it. A report of another run or another step after that end is still refused
// OWNER_STEP_NOT_RUNNING. The controls: a route that judges the report on the issue's place alone
// (record.OwnerStepRuns) refuses the owner's rated report OWNER_STEP_NOT_RUNNING, since a done issue
// runs no step; and a route that reads only an open retro (readOwnerPlace without its read of the
// retro its report ended) refuses the report sent again OWNER_STEP_NOT_RUNNING, though the first
// was recorded.
func TestTheOwnersRetroAfterACloseIsReportedWithCompleteStep(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	h, _, facts := workflowHarness(t)
	seedIssueAt(t, h, key, phase.Admitted)
	seedOwnerPlan(t, h, key, "tester", record.ReportedPlace(0))
	owner := newLiveClaim(t, h, key, claim.RoleArchitect)
	run := ownerRunAt(t, h, key, "a", 0)
	generation := closeWithOwnersRetro(t, h, key, owner.token)
	rated := map[string]any{"planRating": 4, "planReason": "The steps fit the work."}

	refused(t, completeStep(h, ownerReportBody(t, owner, run, nil)), http.StatusBadRequest, "PLAN_RATING_REQUIRED")
	refused(t, completeStep(h, ownerReportBody(t, owner, run, map[string]any{"verdict": "pass", "planRating": 4, "planReason": "The steps fit the work."})),
		http.StatusBadRequest, "RETRO_VERDICT_UNEXPECTED")
	anotherRun := ownerReportBody(t, owner, run, rated)
	anotherRun["run"] = run.Ref.Starts() + 1
	refused(t, completeStep(h, anotherRun), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	anotherStep := ownerReportBody(t, owner, run, rated)
	anotherStep["step"] = 1
	refused(t, completeStep(h, anotherStep), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	other := newLiveClaim(t, h, "LEGION-209", claim.RoleArchitect)
	notOwners := ownerReportBody(t, owner, run, rated)
	notOwners["grantId"] = other.grant(t)
	refused(t, completeStep(h, notOwners), http.StatusForbidden, "NOT_THE_OWNER")
	if got := facts.recorded(); len(got) != 0 {
		t.Fatalf("the refused reports recorded %#v, want nothing", got)
	}

	if answer := completeStep(h, ownerReportBody(t, owner, run, rated)); answer.Code != http.StatusOK {
		t.Fatalf("the owner's rated report of its retro after the close = %d: %s, want it taken", answer.Code, answer.Body)
	}
	got := facts.recorded()
	want := intake.RetroReport{Issue: key, Claim: owner.token, Generation: generation, OwnerRun: run.Ref,
		PlanRating: record.PlanRating{Rating: 4, Reason: "The steps fit the work."}}
	if len(got) != 1 || got[0] != want {
		t.Fatalf("the report recorded %#v, want one retro report of the owner's claim on run %d with its rating: %#v", got, generation, want)
	}
	var outcome, endedBy string
	var endedAt time.Time
	ended := func() {
		t.Helper()
		if err := h.store.Pool().QueryRow(context.Background(), `select coalesce(outcome, ''), coalesce(ended_by, ''), ended_at from run_retros where issue = $1 and generation = $2`,
			key, int64(generation)).Scan(&outcome, &endedBy, &endedAt); err != nil || outcome != string(record.RetroOutcomePassed) || endedBy != string(record.RetroEndReport) {
			t.Fatalf("the retro after the close ended %q by %q (%v), want passed by the report", outcome, endedBy, err)
		}
	}
	ended()
	reportedAt := endedAt
	refused(t, completeStep(h, ownerReportBody(t, owner, run, rated)), http.StatusConflict, "HANDOFF_ALREADY_RECORDED")
	refused(t, completeStep(h, anotherRun), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	refused(t, completeStep(h, anotherStep), http.StatusConflict, "OWNER_STEP_NOT_RUNNING")
	if got := facts.recorded(); len(got) != 1 {
		t.Fatalf("the reports sent once the retro ended recorded %#v, want nothing more", got[1:])
	}
	if ended(); !endedAt.Equal(reportedAt) {
		t.Fatalf("the report sent again moved the retro's end from %s to %s, want it as the report ended it", reportedAt, endedAt)
	}
}

func TestAnOwnersEndedAfterCloseRetroNamesWhyItEnded(t *testing.T) {
	t.Parallel()
	for _, cause := range []record.RetroEndCause{record.RetroEndBound, record.RetroEndTodo, record.RetroEndReturn} {
		t.Run(string(cause), func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-208"
			h, _, facts := workflowHarness(t)
			seedIssueAt(t, h, key, phase.Admitted)
			seedOwnerPlan(t, h, key, "tester", record.ReportedPlace(0))
			owner := newLiveClaim(t, h, key, claim.RoleArchitect)
			run := ownerRunAt(t, h, key, "a", 0)
			generation := closeWithOwnersRetro(t, h, key, owner.token)
			if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				retro, err := records.NewestRetroAfterClose(ctx, tx, key)
				if err != nil {
					return err
				}
				at := *retro.OpenedAt
				if cause == record.RetroEndBound {
					at = *retro.BoundAt
				}
				if _, _, err := records.EndRetroAfterClose(ctx, tx, key, generation, at, record.RetroOutcomeStopped, cause); err != nil {
					return err
				}
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				return err
			}); err != nil {
				t.Fatal(err)
			}
			retro := runRetroRow(t, h, key, generation)
			before := outboxRowsOf(t, h, key)
			message := refused(t, completeStep(h, ownerReportBody(t, owner, run,
				map[string]any{"planRating": 4, "planReason": "The steps fit."})), http.StatusConflict, "RETRO_NOT_OPEN")
			if !strings.Contains(message, retro.EndedHow()) {
				t.Fatalf("refusal %q does not name the stored end %q", message, retro.EndedHow())
			}
			noOwnerFact(t, facts)
			if got := outboxRowsOf(t, h, key); got != before {
				t.Fatalf("ended retro report queued %d rows, want none", got-before)
			}
			if got := runRetroRow(t, h, key, generation); got.EndedBy != cause || got.Outcome != retro.Outcome || !got.EndedAt.Equal(*retro.EndedAt) {
				t.Fatalf("refused report changed the ended retro: %+v", got)
			}
		})
	}
}
