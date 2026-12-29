package workflowcore_test

import (
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	engine "github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func putDefaultTaskLine(ctx context.Context, tx pgx.Tx, version int, roles ...string) error {
	records, builtin := record.NewStore(), plan.BuiltinRoles()
	given := record.PlanVersion{Issue: issueKey, Generation: 7, Version: version, ArtifactID: "plan", Source: record.PlanSourceOwner, GivenAt: epoch.Add(-4 * time.Hour)}
	task := record.PlanTask{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, PlanVersion: version, BlockText: "Do the work.", State: record.TaskWaiting}
	steps := make([]record.PlanStep, len(roles))
	for i, role := range roles {
		steps[i] = record.PlanStep{Issue: issueKey, Generation: 7, Task: plan.DefaultTask, Position: i + 1, Role: role, Type: builtin[role].Type}
		if role == "acceptance" {
			steps[i].AgentKey = "owner"
		}
	}
	return records.PutPlan(ctx, tx, given, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps))
}

func endedReviewAt(ctx context.Context, tx pgx.Tx, place record.TaskPlace, entry int64) error {
	records := record.NewStore()
	task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, plan.DefaultTask)
	if err != nil {
		return err
	}
	token, err := claim.NewToken("legion", issueKey, claim.RoleReviewer)
	if err != nil {
		return err
	}
	started := epoch.Add(-3 * time.Hour)
	run, err := records.StartRun(ctx, tx, task, place, record.RunStart{Claim: token, StartedAt: started,
		Entry: record.RunEntry{Entry: entry, Task: "review", Given: "review"},
		Record: func(ref record.StepRef) record.StepRecord {
			return record.StepRecord{ID: engine.StepID(issueKey, 7, ref.Place(), ref.Starts()), Task: plan.DefaultTask, Step: place.Position,
				Kind: place.Kind, Role: "reviewer", Type: string(plan.TypeReview), Agent: string(token), Generation: 7, StartedAt: &started}
		}})
	if err != nil {
		return err
	}
	_, _, err = records.EndRun(ctx, tx, run.Ref, "h0")
	return err
}

func acceptedWhereAReviewerStood(t *testing.T) *rig {
	t.Helper()
	r := newRig(t, phase.Admitted)
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records, accepting := record.NewStore(), contractStep(2)
		if err := putDefaultTaskLine(ctx, tx, 1, "implementer", "reviewer", "acceptance"); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-4*time.Hour), true); err != nil {
			return err
		}
		if err := endedReviewAt(ctx, tx, accepting, 3); err != nil {
			return err
		}
		if err := putDefaultTaskLine(ctx, tx, 2, "implementer", "acceptance"); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, *issue, phase.Accepting); err != nil {
			return err
		}
		acceptance, ran, err := records.LatestRun(ctx, tx, issueKey, accepting.StepPlace(plan.DefaultTask))
		if err != nil || !ran || acceptance.Role != claim.RoleArchitect || acceptance.Entry.Entry != 0 {
			return fmt.Errorf("the latest run at the acceptance = %+v (ran %t, %v), want the architect's of entry 0", acceptance, ran, err)
		}
		if _, _, err := records.EndRun(ctx, tx, acceptance.Ref, "h1"); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
			values ($1, $2, 'step', 2, 7, null, $3)`, issueKey, plan.DefaultTask, epoch.Add(-time.Minute)); err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, issueKey, 7, plan.DefaultTask, "h1"); err != nil {
			return err
		}
		if err := records.SetJoinedHeads(ctx, tx, issueKey, 7, plan.DefaultTask, "h1", nil); err != nil {
			return err
		}
		return waitForAttestation(ctx, tx, plan.DefaultTask)
	})
	r.seedPullRequest(record.PullRequest{State: record.PullRequestOpen, HeadSHA: "h1"})
	return r
}

func TestAnAcceptedTaskHeldAtAPlaceAReviewerStoodAtGoesOnToItsMerge(t *testing.T) {
	t.Parallel()
	r := acceptedWhereAReviewerStood(t)
	stood := r.load(workflow.NewSettle(0))
	entries := map[string]int64{}
	for _, run := range stood.Runs {
		if run.Place == 2 {
			entries[run.Role] = run.Entry
		}
	}
	if task := stood.Tasks[0]; task.At != 2 || task.Wait != workflow.WaitAttestation || !workflow.WaitsAtMergeGate(task) ||
		!reflect.DeepEqual(entries, map[string]int64{"reviewer": 3, "architect": 0}) {
		t.Fatalf("the rows load task %+v with the runs %+v; want it at its acceptance, waiting for its attestation read, with the reviewer's run of entry 3 and the architect's of entry 0 there", task, stood.Runs)
	}

	r.apply("settle:stuck", workflow.NewSettle(0))
	reads := payloads[record.TaskAttestationRead](r, record.OutboxKindTaskAttestationRead)
	want := []record.TaskAttestationRead{{Generation: 7, Task: plan.DefaultTask, AttestationPosition: 2}}
	if !reflect.DeepEqual(reads, want) {
		t.Fatalf("the settle queues the reads %+v; want %+v, of the acceptance's run", reads, want)
	}
	var task record.PlanTask
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		stored, err := records.Plan(ctx, tx, issueKey, 7)
		if err != nil {
			return err
		}
		task, _ = stored.TaskOf(plan.DefaultTask)
		latest, _, err := records.LatestRun(ctx, tx, issueKey, task.Place.StepPlace(task.Task))
		if err == nil && !task.ReadsRun(latest, reads[0].AttestationPosition, reads[0].AttestationEntry) {
			return fmt.Errorf("the queued read %+v does not name the latest run %+v at the place, so the outbox drops it", reads[0], latest)
		}
		return err
	})

	flow := engine.New(record.NewStore(), engine.Config{Project: "LEGION", Clock: func() time.Time { return epoch }}, slog.New(slog.DiscardHandler), workflowtest.Core)
	result, err := intake.ApplyFact(t.Context(), r.facts, "outbox", "read:1", intake.TaskJoined{Issue: issueKey, Generation: 7, Task: task.Task,
		Branch: task.BranchOf(issueKey), Needs: task.Needs, Attempt: reads[0].Attempt, Head: "h1", SourceHeads: map[string]string{},
		Inputs: map[string]string{record.HeadReadKey(task.Task): "h1"}, ReadAttestations: true,
		AttestationPosition: reads[0].AttestationPosition, AttestationEntry: reads[0].AttestationEntry}, flow)
	if err != nil || result.Refusal != nil {
		t.Fatalf("the read's answer = %+v, %v; want it taken", result, err)
	}
	after := r.load(workflow.NewSettle(0)).Tasks[0]
	step := after.Line[after.At-1]
	if after.State != workflow.TaskRunning || step.Phase != workflow.Merging || after.Wait == workflow.WaitAttestation {
		t.Fatalf("after the read's answer the task = %+v; want it running at its merge", after)
	}
	merger := 0
	for _, start := range r.starts() {
		if start.Op == "start" && start.Role == claim.RoleMerger {
			merger++
		}
	}
	if merger != 1 {
		t.Fatalf("the merger's starts = %d of %+v; want 1", merger, r.starts())
	}
}
