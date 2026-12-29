package daemon

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func seedMergingChild(t *testing.T, pool *store.Pool) {
	t.Helper()
	version := record.PlanVersion{Issue: "CAPTURE-1", Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner, GivenAt: time.Now()}
	child := record.PlanTask{Issue: "CAPTURE-1", Generation: 1, Task: "child", PlanVersion: 1, BlockText: "Task child.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: "CAPTURE-1", Generation: 1, Task: "child", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: "CAPTURE-1", Generation: 1, Task: "child", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
	}
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPlan(ctx, tx, version, []record.PlanTask{child}, steps)
	}); err != nil {
		t.Fatalf("record CAPTURE-1's plan of one task, child: %v", err)
	}
	seedObservationMerge(t, pool)
}

func childTask(t *testing.T, pool *store.Pool) record.PlanTask {
	t.Helper()
	var child record.PlanTask
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(ctx, tx, "CAPTURE-1", 1)
		if err != nil {
			return err
		}
		var found bool
		if child, found = stored.TaskOf("child"); !found {
			return fmt.Errorf("the plan holds no task child")
		}
		return nil
	}); err != nil {
		t.Fatalf("read task child of CAPTURE-1: %v", err)
	}
	return child
}

func TestABasePushRecoversAMissedTaskMerge(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name string
		push func(branch, before, after string) intake.Fact
	}{
		{name: "base push", push: func(branch, before, after string) intake.Fact {
			return intake.BasePush{Repo: "acme/widgets", Branch: branch, Before: before, After: after}
		}},
		{name: "push", push: func(branch, before, after string) intake.Fact {
			return intake.Push{Repo: "acme/widgets", Branch: branch, Before: before, After: after, Pusher: "a-person"}
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			mergedAt := captureHeadUpdated.Add(time.Minute)
			open := observedPull(t, cleanPull, "code", captureHeadUpdated, false)
			merged := observedPull(t, cleanPull, "code", mergedAt, true)
			rig := newReadRig(t, seedMergingChild, func(read int32) pullAnswer {
				if read == 1 {
					return open
				}
				return merged
			})
			if child := childTask(t, rig.pool); child.State != record.TaskRunning || child.Place.Kind != record.PlaceMerge ||
				child.BranchOf("CAPTURE-1") != "legion/CAPTURE-1" {
				t.Fatalf("task child is %+v, want it running at its merge on legion/CAPTURE-1", child)
			}

			readCapture(t, rig.w)
			if at, pr := capturePhase(t, rig.pool); at != phase.Merging || pr.State != record.PullRequestOpen || pr.HeadSHA != "code" || pr.Base != "main" {
				t.Fatalf("after GitHub's open answer CAPTURE-1 stands in %s with %+v, want merging with #86 open at code on main", at, pr)
			}
			before := rig.requests.counts()
			if before["/repos/acme/widgets/pulls/86"] != 1 || before["/graphql"] != 0 || rig.reads.Load() != 1 {
				t.Fatalf("the read before the merge made %v, want one GET of #86 and no query", before)
			}
			if running, waiting := ladders(rig.w); running != 0 || waiting != 0 {
				t.Fatalf("the read before the merge left %d running and %d waiting merge-state reads, want none", running, waiting)
			}

			facts := &outboxFactHandler{}
			rig.w.handlers = append(rig.w.handlers, facts)
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				rig.w.readMergeStates(ctx)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the merge-state reader stopping", stopped)
			})

			onRelease := shape.push("release", "release-1", "release-2")
			applyFact(t, rig.pool, "github", "push-onto-release", onRelease, rig.w.handlers...)
			if running, waiting := ladders(rig.w); running != 0 || waiting != 0 || rig.requests.counts()["/graphql"] != 0 {
				t.Fatalf("the push onto release left %d running and %d waiting merge-state reads and GitHub read %v, want no read: no pull request is recorded on release",
					running, waiting, rig.requests.counts())
			}
			if at, pr := capturePhase(t, rig.pool); at != phase.Merging || pr.State != record.PullRequestOpen {
				t.Fatalf("after the push onto release CAPTURE-1 stands in %s with %+v, want merging with #86 open", at, pr)
			}

			onMain := shape.push("main", "main-1", "main-2")
			applyFact(t, rig.pool, "github", "push-onto-main", onMain, rig.w.handlers...)
			testwait.Eventually(t, "the read the push onto main asked for to record GitHub's merge of #86, and its batch to end", func() bool {
				_, pr := capturePhase(t, rig.pool)
				running, waiting := ladders(rig.w)
				return pr.State == record.PullRequestMerged && running == 0 && waiting == 0
			})
			assertObservedMerge(t, rig.pool, "code", mergedAt)
			if child := childTask(t, rig.pool); child.State != record.TaskDone {
				t.Fatalf("after its merge task child is %+v, want it done", child)
			}
			want := maps.Clone(before)
			want["/graphql"] = 1
			if got := rig.requests.counts(); !maps.Equal(got, want) || rig.reads.Load() != 2 {
				t.Fatalf("GitHub was read %v (%d pull-request answers), want %v: the read before the merge and one query of main's batch", got, rig.reads.Load(), want)
			}
			applied := facts.facts()
			if len(applied) != 3 || !reflect.DeepEqual(applied[0], onRelease) || !reflect.DeepEqual(applied[1], onMain) {
				t.Fatalf("the facts applied after the read before the merge were %+v, want the push onto release, the push onto main, then GitHub's merge alone", applied)
			}
			merge, ok := applied[2].(intake.PullRequestMerged)
			if !ok || merge.Repo != "acme/widgets" || merge.Number != 86 || merge.HeadSHA != "code" || merge.MergeSHA != "merged-code" ||
				merge.Base != "main" || !merge.MergedAt.Equal(mergedAt) {
				t.Fatalf("the push onto main's read applied %+v, want GitHub's merge of #86 at code into main as merged-code at %s", applied[2], mergedAt)
			}
		})
	}
}
