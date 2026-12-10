package intake

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestLateAttestationReportRequiresTheCurrentReviewerRun(t *testing.T) {
	t.Parallel()
	ctx, pool, records := t.Context(), migratedPool(t), record.NewStore()
	var stored *record.StoredPlan
	var runs [5]record.Run
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		plans := make([]*record.StoredPlan, 0, 3)
		for _, at := range []struct {
			issue      string
			generation uint64
		}{{"LEGION-208", 2}, {"LEGION-208", 1}, {"LEGION-209", 2}} {
			var tasks []record.PlanTask
			var steps []record.PlanStep
			for _, id := range []string{"c", "d"} {
				tasks = append(tasks, record.PlanTask{Issue: at.issue, Generation: at.generation, Task: id, PlanVersion: 1,
					BlockText: "Review the implementation.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}})
				for _, position := range []int{1, 2} {
					steps = append(steps, record.PlanStep{Issue: at.issue, Generation: at.generation, Task: id, Position: position,
						Role: string(claim.RoleReviewer), Type: plan.TypeReview})
				}
			}
			if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: at.issue, Generation: at.generation, Version: 1,
				ArtifactID: "review-plan", Source: record.PlanSourceOwner}, tasks, steps); err != nil {
				return err
			}
			p, err := records.Plan(ctx, tx, at.issue, at.generation)
			if err != nil {
				return err
			}
			plans = append(plans, p)
		}
		stored = plans[0]
		stored.TaskAttestations = true
		for i := range stored.Tasks {
			stored.Tasks[i].StepWait = record.StepWaitAttestation
		}
		for i, at := range []struct {
			stored   *record.StoredPlan
			task     string
			position int
		}{{plans[0], "c", 2}, {plans[0], "d", 2}, {plans[1], "c", 2}, {plans[2], "c", 2}, {plans[0], "c", 1}} {
			task, _ := at.stored.TaskOf(at.task)
			token, err := claim.NewToken("legion", task.ID.Issue(), claim.RoleReviewer)
			if err != nil {
				return err
			}
			run, err := records.StartRun(ctx, tx, task.ID, record.TaskPlace{Kind: record.PlaceStep, Position: at.position}, record.RunStart{
				Claim: token, Entry: record.RunEntry{Entry: 7, Task: "Read the implementation."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: fmt.Sprintf("review-run-%d", i), Task: ref.Task().String(), Kind: ref.Kind(),
						Step: ref.Position(), Generation: ref.Generation(), Role: string(claim.RoleReviewer)}
				},
			})
			if err != nil {
				return err
			}
			runs[i] = run
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	valid := runs[0]
	zeroRef, wrongRole, emptyTask := valid, valid, valid
	zeroRef.Ref = record.StepRef{}
	wrongRole.Role = claim.RoleImplementer
	emptyTask.Entry.Task = ""
	const head = "rejected-head"
	row := record.PhaseRow{StepTask: "c", StepPlace: 2, Role: claim.RoleReviewer,
		Decision: &record.ReviewDecision{State: "changes_requested", Head: head}}
	for _, tc := range []struct {
		name string
		run  record.Run
		want bool
	}{
		{"current reviewer", valid, true},
		{"zero reference", zeroRef, false},
		{"another task", runs[1], false},
		{"earlier generation", runs[2], false},
		{"another issue", runs[3], false},
		{"another place", runs[4], false},
		{"another role", wrongRole, false},
		{"empty entry task", emptyTask, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := LateAttestationReport(stored, "c", 2, row, tc.run, head); got != tc.want {
				t.Fatalf("LateAttestationReport = %t, want %t for run %+v", got, tc.want, tc.run)
			}
		})
	}
}
