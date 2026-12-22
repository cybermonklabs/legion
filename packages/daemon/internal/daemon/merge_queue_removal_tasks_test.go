package daemon

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// TestAMergeQueueRemovalReachesTheMergerOfItsOwnTask holds that a pull request GitHub takes out of
// the merge queue reaches the merger of the task whose pull request it is, and no other worker of
// the issue, where the issue's plan holds two tasks, a and b, that each merge by themselves. GitHub
// removes b's own pull request from the queue at the head the record holds, for a reason that is no
// merge (`CI_FAILURE`), and answers it open. Every merge runs on the merger's one claim: a merge
// holds the merger's agent while it runs, and a second merge waits for it.
//
//  1. a runs at its implementer's step, so the issue stands in implementing, the phase of its
//     least finished work, while b runs its merge. The daemon reads the pull request once, wakes
//     the released merger, and tells it once, with the message record.MergeQueueRemoval builds;
//     a's worker is neither woken nor published to, and no phase moves. Its control, the merging
//     rule's test of the issue's phase (`issue.Phase != phase.Merging`, workflow.MergingAt)
//     restored alone, drops the removal, and fails this row alone.
//  2. a is held at its implementer's step, its own pull request open, so the issue stands in
//     merging, where b runs its merge; the same holds. Its control, the merging rule's reader of the
//     issue's one merge pull request (MergeRunPullRequestRow) restored in place of the pull
//     request's own task, finds none where two tasks merge and drops the removal. It drops row 1's
//     too, where the phase test alone already fails.
//  3. a runs its merge, holding the merger's agent, and b waits at its merge for that agent, its
//     merge run of an earlier attempt ended. The removal is read once and kept for b's one owed
//     merger start: nothing is published to the merger and the merger is not woken while it works
//     a's merge. Once a's pull request merges and b's merger starts, that start's session is told
//     of b's removal once. Its control, a delivery to the claim that holds the merger's agent now,
//     tells the merger of b's removal while it works a's merge.
//
// It runs on TestADequeuedPullRequestReachesItsMerger's rig.
func TestAMergeQueueRemovalReachesTheMergerOfItsOwnTask(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	beside := rig.seedTwoMerges(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, false, true)
	held := rig.seedTwoMerges(t, phase.Merging, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, true, true)
	waits := rig.seedTwoMerges(t, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, false, false)
	rig.boot(t)

	t.Run("b's merger is told while a works its step", func(t *testing.T) {
		rig.removalReachesB(t, beside)
	})

	t.Run("b's merger is told while a is held at its step", func(t *testing.T) {
		rig.removalReachesB(t, held)
	})

	t.Run("b's removal waits for b's merger start while a's merge holds the merger", func(t *testing.T) {
		rig.removalWaitsForBsStart(t, waits)
	})
}

// twoMerges is one row's issue: its key, the phase it was seeded in, a's and b's pull requests,
// each as the stand-ins serve it and with the claim whose topic the row reads (a's worker on a's,
// b's merger on b's), and the branch each runs on.
type twoMerges struct {
	key              string
	stands           phase.Phase
	a, b             dequeueIssue
	aBranch, bBranch string
}

// seedTwoMerges records, before the boot, one issue standing in stands whose plan holds a and b,
// each an implementer's step that no task needs, so each merges by itself (plan.Merging), and n,
// a done implementer's step that a needs, so the plan records needs and is not held for them
// (record.SinksHold holds a plan of two or more tasks with no needs at all). a runs at
// aAt, held there where aHeld says so, under its implementer at a step and under the merger's claim
// at its merge; b stands at its merge, under the merger's claim, its merge run open where bRuns
// says so and otherwise ended, as an earlier attempt left it. Each task runs on the branch its
// first start gave it, with its own pull request open there, which its runs name. Every claim is
// released, as in seed. The issue is first seeded through seedWorkflowTree, whose default plan is
// then replaced, as TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep replaces it, and the
// workflow's one writer must put the issue where it was seeded (writesAsSeeded).
func (r *dequeueRig) seedTwoMerges(t *testing.T, stands phase.Phase, aAt record.TaskPlace, aHeld, bRuns bool) twoMerges {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	merger := r.claim(t, key, claim.RoleMerger, supervise.StateSuspended)
	aWorker, claims := merger, []supervise.Claim{merger}
	if aAt.Kind == record.PlaceStep {
		aWorker = r.claim(t, key, claim.RoleImplementer, supervise.StateSuspended)
		claims = append(claims, aWorker)
	}
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, startedAgainIssue(r.cfg, key, key, stands), claims...)

	c := twoMerges{key: key, stands: stands,
		a: dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index), merger: aWorker.Token},
		b: dequeueIssue{key: key, number: 301 + index, head: dequeueHead(301 + index), merger: merger.Token}}
	c.a.topic = notify.RoleTopicPrefix + string(c.a.merger)
	c.b.topic = notify.RoleTopicPrefix + string(c.b.merger)
	architect, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	version := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: now}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Change a.", Needs: []string{"n"}, State: record.TaskRunning, Place: aAt},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Change b.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
		{Issue: key, Generation: 1, Task: "n", PlanVersion: 1, BlockText: "Change n.", State: record.TaskDone, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: claim.RoleAgentName(claim.RoleImplementer)},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation",
			Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)},
		{Issue: key, Generation: 1, Task: "n", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation",
			Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber+1)},
	}
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		open, err := r.records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := r.records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := r.records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		for _, started := range []struct {
			task   string
			pull   dequeueIssue
			place  record.TaskPlace
			worker supervise.Claim
			branch *string
			open   bool
		}{{"a", c.a, aAt, aWorker, &c.aBranch, true}, {"b", c.b, record.TaskPlace{Kind: record.PlaceMerge}, merger, &c.bBranch, bRuns}} {
			id := storedTaskID(t, tx, r.records, key, 1, started.task)
			branch, err := r.records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			*started.branch = branch
			pr := openPullRequest(started.pull)
			pr.Branch = branch
			if err := r.records.PutPullRequest(ctx, tx, pr); err != nil {
				return err
			}
			step := 0
			if started.place.Kind == record.PlaceStep {
				step = started.place.Position
			}
			run, err := r.records.StartRun(ctx, tx, id, started.place, record.RunStart{Claim: started.worker.Token, StartedAt: now,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
						Task: started.task, Step: step, Kind: started.place.Kind, Role: string(started.worker.Role),
						Agent: string(started.worker.Token), Generation: 1, StartedAt: &now}
				}})
			if err != nil {
				return err
			}
			if !started.open {
				if _, _, err := r.records.EndRun(ctx, tx, run.Ref, ""); err != nil {
					return err
				}
			}
		}
		if aHeld {
			if err := r.records.HoldTask(ctx, tx, storedTaskID(t, tx, r.records, key, 1, "a"), ""); err != nil {
				return err
			}
		}
		seeded, err := r.records.Issue(ctx, tx, key)
		if err != nil || seeded == nil {
			return fmt.Errorf("read %s back: %v (recorded %t)", key, err, seeded != nil)
		}
		return writesAsSeeded(ctx, tx, r.records, *seeded)
	}); err != nil {
		t.Fatalf("record the two merges of %s: %v", key, err)
	}
	r.track(c.a)
	r.track(c.b)
	return c
}

// publishBRemoval publishes GitHub's removal of b's pull request from the merge queue, with a
// reason that is no merge, and returns the reads of it so far. It fails the row, naming why, where
// the workflow drops the removal rather than queueing its read.
func (r *dequeueRig) publishBRemoval(t *testing.T, c twoMerges) int {
	t.Helper()
	reads := r.publishAs(t, r.cfg.Project+"-dequeued-"+c.key, c.b, c.b.head, map[string]string{"reason": "CI_FAILURE", "head_ref": c.bBranch})
	r.await(t, "the workflow's judgement of the removal of b's pull request", func() bool {
		return len(r.logged(t, dequeueReadQueued, c.key))+len(r.logged(t, dequeueReadDropped, c.key)) > 0
	})
	if dropped := r.logged(t, dequeueReadDropped, c.key); len(dropped) != 0 {
		t.Fatalf("the workflow dropped the removal of b's pull request #%d: %v; want its read queued, since b stands at its merge at that head",
			c.b.number, dropped[0]["why"])
	}
	return reads
}

// removalReachesB holds that b's merger alone is woken and told of b's removal: b's released merger
// is woken, or the row fails naming what the removal's row last waited on; once its session holds
// the role it is told once; GitHub is read once; the issue stands where it was seeded; and a's
// worker is neither woken nor published to.
func (r *dequeueRig) removalReachesB(t *testing.T, c twoMerges) {
	t.Helper()
	reads := r.publishBRemoval(t, c)
	woken := testwait.Holds(testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, func() bool {
		return len(resumesOf(r.rt, c.b.merger)) >= 1
	})
	if !woken {
		t.Fatalf("b's merger %s was not woken for the removal; %d removal rows were written, and the row last waited on %q",
			c.b.merger, outboxWrites(t, r.pool, c.key, record.OutboxKindMergeQueueRemoval), r.lastError(t, c.key, record.OutboxKindMergeQueueRemoval))
	}
	r.registerWoken(t, c.b)
	r.listener.holds(c.b.topic)
	r.await(t, "the removal's row to finish once b's merger holds its role", func() bool {
		return outboxRowsOfKind(t, r.pool, c.key, record.OutboxKindMergeQueueRemoval) == 0
	})
	r.told(t, c.b, false)
	r.readsWere(t, c.b, reads, 1)
	r.wokenOnce(t, c.b)
	if stands := r.phase(t, c.key); stands != c.stands {
		t.Fatalf("%s stands in %s after b's removal, want %s: a removal moves no phase", c.key, stands, c.stands)
	}
	r.nothingPublished(t, c.a)
	if resumes := resumesOf(r.rt, c.a.merger); len(resumes) != 0 {
		t.Fatalf("the runtime resumed a's worker %s %d times for b's removal, want none", c.a.merger, len(resumes))
	}
}

// removalWaitsForBsStart holds that b's removal, read while a's merge holds the merger's agent and
// b waits for it, reaches the merger only with b's own merger start: after the read, nothing is
// published to the merger and the merger is not woken while a's merge runs; once a's pull request
// merges, the merger is woken for b's start, and its session is told of b's removal once, after
// b's merge run opened. GitHub is read once for the removal.
func (r *dequeueRig) removalWaitsForBsStart(t *testing.T, c twoMerges) {
	t.Helper()
	published := time.Now().UTC()
	reads := r.publishBRemoval(t, c)
	r.await(t, "the read of b's pull request to finish", func() bool {
		return len(r.logged(t, dequeueReadLine, c.key)) >= 1 && outboxRowsOfKind(t, r.pool, c.key, record.OutboxKindMergeQueueRead) == 0
	})
	r.readsWere(t, c.b, reads, 1)
	if testwait.Holds(3*time.Second, dequeuePoll, func() bool {
		return len(r.listener.accepted(c.b.topic))+r.listener.refused(c.b.topic) > 0 || len(resumesOf(r.rt, c.b.merger)) > 0
	}) {
		t.Fatalf("while a's merge holds the merger, its topic was delivered %v and refused %d publishes, and the runtime resumed it %d times; want nothing until b's merger starts",
			r.listener.accepted(c.b.topic), r.listener.refused(c.b.topic), len(resumesOf(r.rt, c.b.merger)))
	}
	r.publishAs(t, r.cfg.Project+"-merged-"+c.key+"-a", c.a, c.a.head, mergedKeysOn(c.aBranch, dequeueHead(7000+c.a.number)))
	if !testwait.Holds(testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, func() bool { return len(resumesOf(r.rt, c.b.merger)) >= 1 }) {
		t.Fatalf("the merger %s was not woken for b's merger start once a's pull request merged", c.b.merger)
	}
	r.registerWoken(t, c.b)
	r.listener.holds(c.b.topic)
	r.await(t, "the merger's session to be told of b's removal", func() bool {
		return len(r.listener.accepted(c.b.topic)) >= 1
	})
	r.told(t, c.b, false)
	var started time.Time
	if err := r.pool.QueryRow(context.Background(), `select coalesce(max(started_at), 'epoch') from step_starts where issue = $1 and task = 'b' and kind = $2`,
		c.key, record.PlaceMerge).Scan(&started); err != nil {
		t.Fatal(err)
	}
	if !started.After(published) {
		t.Fatalf("b's latest merge run started at %s, before b's removal at %s: the removal reached no start of b's merger", started, published)
	}
}

// mergedKeysOn is mergedKeys for a closed pull request on branch, merged into mergeCommit.
func mergedKeysOn(branch, mergeCommit string) map[string]string {
	keys := mergedKeys("closed", mergeCommit)
	keys["head_ref"] = branch
	return keys
}
