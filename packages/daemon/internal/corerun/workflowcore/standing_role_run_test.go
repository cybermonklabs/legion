package workflowcore_test

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	engine "github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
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
		records, accepting := record.NewStore(), contractStep(3)
		if err := putDefaultTaskLine(ctx, tx, 1, "implementer", "tester", "reviewer", "acceptance"); err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, issueKey, 7, issueKey, epoch.Add(-4*time.Hour), true); err != nil {
			return err
		}
		if err := endedReviewAt(ctx, tx, accepting, 3); err != nil {
			return err
		}
		if err := putDefaultTaskLine(ctx, tx, 2, "implementer", "tester", "acceptance"); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, issueKey)
		if err != nil {
			return err
		}
		testingIssue, err := recordtest.SeedAt(ctx, tx, records, *issue, phase.Testing)
		if err != nil {
			return err
		}
		if _, err := recordtest.SeedEntry(ctx, tx, records, issueKey, claim.RoleTester, record.RunEntry{
			Entry: 1, Task: "test", Given: "test",
		}, epoch.Add(-2*time.Hour)); err != nil {
			return err
		}
		if _, err := recordtest.SeedAt(ctx, tx, records, testingIssue, phase.Accepting); err != nil {
			return err
		}
		acceptance, ran, err := records.LatestRun(ctx, tx, issueKey, accepting.StepPlace(plan.DefaultTask))
		if err != nil || !ran || acceptance.Role != claim.RoleArchitect || acceptance.Entry.Entry != 0 {
			return fmt.Errorf("the latest run at the acceptance = %+v (ran %t, %v), want the architect's of entry 0", acceptance, ran, err)
		}
		if _, _, err := records.EndRun(ctx, tx, acceptance.Ref, "h1"); err != nil {
			return err
		}
		if err := records.MarkSignedOff(ctx, tx, acceptance.Ref.Task(), accepting, epoch.Add(-time.Minute)); err != nil {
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
		if run.Place == 3 {
			entries[run.Role] = run.Entry
		}
	}
	if len(stood.Tasks) != 1 || !stood.Attests {
		t.Fatalf("the store loads tasks %+v with attestation mode %t, want one attesting task", stood.Tasks, stood.Attests)
	}
	task := stood.Tasks[0]
	if task.At != 3 || task.Wait != workflow.WaitAttestation || !workflow.WaitsAtMergeGate(task) ||
		!reflect.DeepEqual(entries, map[string]int64{"reviewer": 3, "architect": 0}) {
		t.Fatalf("the store loads task %+v with runs %+v at its acceptance, want a held acceptance with the reviewer's entry 3 and architect's entry 0", task, entries)
	}

	r.apply("settle:held", workflow.NewSettle(0))
	held := r.load(workflow.NewSettle(0))
	if task := held.Tasks[0]; task.At != 3 || task.State != workflow.TaskRunning || task.Wait != workflow.WaitAttestation ||
		len(held.Evidence) != 0 {
		t.Fatalf("without an attestation, the store holds task %+v with evidence %+v, want it still held at its acceptance", task, held.Evidence)
	}
	if starts := r.starts(); len(starts) != 0 {
		t.Fatalf("the settle before the tester's attestation queued starts %+v, want none", starts)
	}

	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		run, found, err := records.LatestRun(ctx, tx, issueKey, contractStep(2).StepPlace(plan.DefaultTask))
		if err != nil || !found || run.Role != claim.RoleTester || run.Entry.Entry != 1 {
			return fmt.Errorf("read the tester's first run at place 2: got %+v (found %t, %v)", run, found, err)
		}
		return records.PutAttestation(ctx, tx, record.Attestation{Issue: issueKey, Generation: 7, Task: plan.DefaultTask,
			Attester: plan.DefaultTask, Position: 2, Entry: 1, SourceHead: "h1", ReadHead: "h1", Verdict: workflow.VerdictPass})
	})
	want := []workflow.Attestation{{Task: plan.DefaultTask, Attester: plan.DefaultTask, Position: 2, Entry: 1,
		SourceHead: "h1", ReadHead: "h1", Verdict: workflow.VerdictPass}}
	if stored := r.load(workflow.NewSettle(0)); !reflect.DeepEqual(stored.Evidence, want) {
		t.Fatalf("the store loads evidence %+v, want the tester's attestation %+v", stored.Evidence, want)
	}
	result := r.apply("settle:attested", workflow.NewSettle(0))
	var ended []workflow.StepRecord
	for _, effect := range workflowEffects(result.Effects) {
		if effect.Kind == workflow.EffectEndStep && effect.Step.Task == plan.DefaultTask && effect.Step.Place == 3 {
			ended = append(ended, effect.Step)
		}
	}
	if len(ended) != 1 || ended[0].Role != workflow.Architect || ended[0].Entry != 0 || ended[0].Result != workflow.ResultPassed {
		t.Fatalf("ends at the acceptance = %+v, want one passed end of the owner's entry 0", ended)
	}
	after := r.load(workflow.NewSettle(0)).Tasks[0]
	if after.State != workflow.TaskRunning || after.At < 1 || after.At != int64(len(after.Line)) ||
		after.Line[after.At-1].Phase != workflow.Merging || after.Wait != "" {
		t.Fatalf("after the tester's attestation the store holds task %+v, want it running at its merge", after)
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
