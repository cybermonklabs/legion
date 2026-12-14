package record_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A root's design is complete when its plan is given at its generation, so PlansGivenAt answers
// the moment the first version at each issue's own generation was given, whatever its source, and
// no moment for an issue whose plans are all of an earlier generation, or that has none.
func TestPlansGivenAtIsTheFirstVersionAtTheIssuesGeneration(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const (
		replanned = "LEGION-400"
		earlier   = "LEGION-401"
		unplanned = "LEGION-402"
		defaulted = "LEGION-403"
	)
	t0 := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		for _, given := range []struct {
			issue      string
			generation uint64
			version    int
			at         time.Time
		}{
			{replanned, 1, 1, t0},
			{replanned, 2, 1, t0.Add(time.Hour)},
			{replanned, 2, 2, t0.Add(2 * time.Hour)},
			{earlier, 1, 1, t0},
		} {
			v, tasks, steps := ownersPlan(given.issue, given.generation, given.version, planOwner, given.at)
			putPlan(t, tx, v, tasks, steps)
		}
		defaults := PlanVersion{Issue: defaulted, Generation: 1, Version: 0, Source: PlanSourceDefault, GivenAt: t0.Add(3 * time.Hour)}
		must(t, records.PutPlan(ctx, tx, defaults, []PlanTask{{Issue: defaulted, Generation: 1, Task: "default",
			BlockText: "The project's default steps.", State: TaskWaiting}}, nil))
	})
	inTx(t, st, func(tx pgx.Tx) {
		given, err := records.PlansGivenAt(ctx, tx, []Issue{{Key: replanned, Generation: 2}, {Key: earlier, Generation: 2},
			{Key: unplanned, Generation: 1}, {Key: defaulted, Generation: 1}})
		must(t, err)
		want := map[string]time.Time{replanned: t0.Add(time.Hour), defaulted: t0.Add(3 * time.Hour)}
		if len(given) != len(want) {
			t.Fatalf("PlansGivenAt = %v, want %v", given, want)
		}
		for issue, at := range want {
			if !given[issue].Equal(at) {
				t.Fatalf("PlansGivenAt = %v, want %v: the first version at each issue's generation", given, want)
			}
		}
		none, err := records.PlansGivenAt(ctx, tx, nil)
		if err != nil || len(none) != 0 {
			t.Fatalf("PlansGivenAt of no issues = %v, %v, want nothing", none, err)
		}
	})
}

// A root has one approval seed of a generation pending at a time: a queue beside one no lane holds
// queues nothing, since that one reads Dispatch when it runs, and keeps its earlier deadline. A
// queue of another generation queues its own, and so does a queue beside a seed a lane holds now,
// which may have read Dispatch already. A seed names the deadline of its read, so one with no
// deadline is refused and queues nothing.
func TestAnApprovalSeedIsQueuedOncePerPendingGenerationAndNamesItsDeadline(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const root = "LEGION-410"
	at := time.Date(2026, 12, 14, 7, 0, 0, 0, time.UTC)
	seed := func(generation uint64, queuedAt time.Time) ApprovalSeed {
		return ApprovalSeed{Generation: generation, Deadline: queuedAt.Add(ApprovalReadBound)}
	}
	queue := func(payload ApprovalSeed, queuedAt time.Time, want bool) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			queued, err := EnqueueApprovalSeed(ctx, tx, records, root, payload, queuedAt)
			must(t, err)
			if queued != want {
				t.Fatalf("the queue of %+v at %s queued %t, want %t", payload, queuedAt, queued, want)
			}
		})
	}
	pending := func() []ApprovalSeed {
		t.Helper()
		var seeds []ApprovalSeed
		inTx(t, st, func(tx pgx.Tx) {
			for _, payload := range rowsText(t, tx, `select payload::text from outbox where kind = $1 and issue = $2 order by id`,
				string(OutboxKindApprovalSeed), root) {
				var read ApprovalSeed
				must(t, json.Unmarshal([]byte(payload), &read))
				seeds = append(seeds, read)
			}
		})
		return seeds
	}

	first := seed(2, at)
	queue(first, at, true)
	queue(seed(2, at.Add(time.Minute)), at.Add(time.Minute), false)
	if got := pending(); len(got) != 1 || !got[0].Deadline.Equal(first.Deadline) {
		t.Fatalf("the seeds of %s after a second queue of generation 2 = %+v, want the first alone, with its deadline %s", root, got, first.Deadline)
	}
	queue(seed(3, at), at, true)

	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `update outbox set lease_token = 'a-lane', lease_until = $3
			where kind = $1 and issue = $2 and (payload->>'generation')::bigint = 2`, string(OutboxKindApprovalSeed), root, at.Add(time.Hour))
		must(t, err)
	})
	queue(seed(2, at.Add(2*time.Minute)), at.Add(2*time.Minute), true)
	queue(seed(2, at.Add(3*time.Minute)), at.Add(3*time.Minute), false)
	if got := pending(); len(got) != 3 {
		t.Fatalf("the seeds of %s = %+v, want three: the leased one of generation 2, generation 3's, and the one queued beside the lease", root, got)
	}

	inTx(t, st, func(tx pgx.Tx) {
		_, err := EnqueueApprovalSeed(ctx, tx, records, "LEGION-411", ApprovalSeed{Generation: 2}, at)
		if err == nil || !strings.Contains(err.Error(), "deadline") {
			t.Fatalf("the queue of a seed with no deadline = %v, want it refused naming the deadline", err)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		if got := rowsText(t, tx, `select id::text from outbox where issue = 'LEGION-411'`); len(got) != 0 {
			t.Fatalf("the refused seed queued rows %v, want none", got)
		}
	})
}

// An implementation step whose tree's project requires approval waits for it as a step waits for
// its agent: the store writes the wait with its moment and keeps the start for after it, a later
// wait takes its own moment, and the end of the wait clears it.
func TestAStepWaitsForApprovalWithItsMomentAndItsKeptStart(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	t0, t1 := planGivenAt.Add(time.Minute), planGivenAt.Add(2*time.Minute)
	kept := WaitedStart{StepWaitFrom: phase.Planning, StartReport: "the plan of a", StartReason: "the planner passed",
		StartTask: "Implement a."}
	inTx(t, st, func(tx pgx.Tx) {
		heldPlanTasks(t, tx)
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitApproval, &t0))
		must(t, records.KeepWaitedStart(ctx, tx, planIssue, 1, "c", kept))
	})
	inTx(t, st, func(tx pgx.Tx) {
		got := taskOf(t, tx, planIssue, 1, "c")
		if got.StepWait != StepWaitApproval || got.StepWaitSince == nil || !got.StepWaitSince.Equal(t0) {
			t.Fatalf("task c's step waits for %q since %v, want approval since %s", got.StepWait, got.StepWaitSince, t0)
		}
		if !reflect.DeepEqual(got.WaitedStart, kept) {
			t.Fatalf("task c keeps the start %+v for after its wait, want %+v", got.WaitedStart, kept)
		}
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitApproval, &t1))
		if got := taskOf(t, tx, planIssue, 1, "c"); got.StepWait != StepWaitApproval || !got.StepWaitSince.Equal(t1) {
			t.Fatalf("task c's step waits for %q since %v after a later wait, want approval since %s", got.StepWait, got.StepWaitSince, t1)
		}
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "c", StepWaitNone, nil))
		if got := taskOf(t, tx, planIssue, 1, "c"); got.StepWait != StepWaitNone || got.StepWaitSince != nil {
			t.Fatalf("task c's step waits for %q since %v once the wait ended, want nothing", got.StepWait, got.StepWaitSince)
		}
	})
}

// A task's `serves` is what its version's block says: it reads back as written, a later version
// writes it over, and a carry to the next generation, which starts the plan again or carries its
// run, takes it with the task. A task whose block cites nothing reads none.
func TestATasksServesIsKeptByItsPlanAndItsCarry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	spec, checks := "dispatch://LEGION-208/spec#b-r1", "dispatch://LEGION-208/artifact/verification-md#b-c2"
	v1, tasks1, steps1 := ownersPlan(planIssue, 1, 1, planOwner, planGivenAt)
	tasks1[0].Needs = nil
	tasks1[0].Serves = []string{spec, checks}
	tasks1 = append(tasks1, PlanTask{Issue: planIssue, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Document the widget.",
		StepsByDefault: true, State: TaskWaiting})
	steps1 = append(steps1, PlanStep{Issue: planIssue, Generation: 1, Task: "b", Position: 1, Role: planStepOne, Type: "implementation"})
	serves := func(tx pgx.Tx, generation uint64) map[string][]string {
		t.Helper()
		stored := readPlan(t, tx, planIssue, generation)
		if stored == nil {
			t.Fatalf("no plan of %s at generation %d", planIssue, generation)
		}
		got := map[string][]string{}
		for _, task := range stored.Tasks {
			got[task.Task] = task.Serves
		}
		return got
	}

	inTx(t, st, func(tx pgx.Tx) {
		putPlan(t, tx, v1, tasks1, steps1)
		if got, want := serves(tx, 1), map[string][]string{"a": {spec, checks}, "b": nil}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the serves of each task = %v, want %v", got, want)
		}
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 2, false))
		must(t, records.CarryPlan(ctx, tx, planIssue, 1, 3, true))
		for _, generation := range []uint64{2, 3} {
			if got, want := serves(tx, generation), map[string][]string{"a": {spec, checks}, "b": nil}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the serves of each task carried to generation %d = %v, want %v", generation, got, want)
			}
		}
		v2, tasks2, steps2 := ownersPlan(planIssue, 1, 2, planOwner, planGivenAt.Add(time.Hour))
		tasks2[0].Needs = nil
		tasks2[0].Serves = []string{checks}
		putPlan(t, tx, v2, tasks2, steps2)
		if got := serves(tx, 1)["a"]; !reflect.DeepEqual(got, []string{checks}) {
			t.Fatalf("the serves of task a after version 2 = %v, want version 2's %v", got, []string{checks})
		}
	})
}
