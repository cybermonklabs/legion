package record_test

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestAnOwingRetroKeepsItsActualTaskAndAttemptAfterANewerGenerationStarts(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	records := record.NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		ctx := t.Context()
		issue := issueFixture(planIssue)
		must(t, records.PutIssue(ctx, tx, issue))
		owner, err := record.OwnerClaim(issue)
		must(t, err)
		var previous record.Run
		for _, generation := range []uint64{2, 3} {
			v := record.PlanVersion{Issue: issue.Key, Generation: generation, Version: 1, ArtifactID: planAuthor, Source: record.PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
			tasks := []record.PlanTask{{Issue: issue.Key, Generation: generation, Task: "a", PlanVersion: 1, State: record.TaskWaiting, BlockText: "Build the widget."}}
			steps := []record.PlanStep{{Issue: issue.Key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: plan.TypeImplementation, AgentKey: "owner"}}
			putPlan(t, tx, v, tasks, record.NameAgents(nil, nil, nil, steps))
			id, err := recordtest.TaskOf(ctx, tx, records, issue.Key, generation, "a")
			must(t, err)
			run, err := records.StartRun(ctx, tx, id, record.TaskPlace{Kind: record.PlaceRetro}, record.RunStart{Claim: owner, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: fmt.Sprintf("retro-%d-%d", generation, ref.Starts()), Task: "a", Kind: record.PlaceRetro, Role: string(claim.RoleImplementer), Agent: string(owner), Generation: generation}
			}})
			must(t, err)
			if generation == 2 {
				previous = run
				_, _, err = records.EndRun(ctx, tx, run.Ref, "")
				must(t, err)
			} else if run.Ref.Starts() <= previous.Ref.Starts() {
				t.Fatalf("new generation did not allocate a later actual attempt: %+v, %+v", previous, run)
			}
		}
		got, found, err := records.RetroStepRun(ctx, tx, issue.Key, 2)
		must(t, err)
		if !found || got.Ref != previous.Ref || got.Mark != record.RunEnded || got.Claim != owner {
			t.Fatalf("owing-generation read = %+v, found %t; want %+v", got, found, previous.Ref)
		}
		latest, found, err := records.LatestRun(ctx, tx, issue.Key, record.StepPlace{Task: "a", Kind: record.PlaceRetro})
		must(t, err)
		if !found || latest.Ref.Generation() != 3 || latest.Ref == got.Ref {
			t.Fatalf("fixture lacks the newer competing run: %+v", latest)
		}
	})
}
