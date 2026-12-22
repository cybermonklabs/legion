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
//     issue's one merge pull request (MergeRunPullRequestRow naming no task) in place of the pull
//     request's own task's, finds none where two tasks merge and drops the removal in every row.
//  3. a runs its merge, holding the merger's agent, and b stands at its merge with no merge run
//     open: its merger's start waits for that agent (D4). The removal is read once and kept for
//     b's one owed merger start: nothing is published to the merger and the merger is not woken
//     while it works a's merge. Then a's pull request merges and b's merge run opens on the
//     merger's claim, as the start of b's merger the take frees opens it (workflow's
//     StartWaitedStep); the merger is woken and its session is told of b's removal once. The test
//     opens that run itself: at this release a task's merge gate waits for every other task to be
//     done, so b reaches its merge only once a's merge is taken, and no flow of the engine puts b
//     at its merge while a's merge holds the agent. Its control, a delivery to the claim that holds
//     the merger's agent now, tells the merger of b's removal while it works a's merge, inside the
//     quiet window.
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

// twoMerges is one row's issue: its key, the phase it was seeded in, and a's and b's pull requests,
// each as the stand-ins serve it, on the branch its task runs on, and with the claim whose topic
// the row reads (a's worker on a's, b's merger on b's).
type twoMerges struct {
	key    string
	stands phase.Phase
	a, b   dequeueIssue
}

// seedTwoMerges records, before the boot, one issue standing in stands whose plan holds a and b,
// each an implementer's step that needs nothing, so each merges by itself (plan.Merging). a runs at
// aAt, held there where aHeld says so, under its implementer at a step and under the merger's claim
// at its merge; b stands at its merge, under the merger's claim, its merge run open where bRuns
// says so and otherwise ended, as an earlier attempt left it. The run walks each task's retro
// beside its merge, as a run this release starts does (record.Store.MarkRunStarted), so a task's
// line ends at its merge. Each task runs on the branch its first start gave it, with its own pull
// request open there, which its runs name. Every claim is released, as in seed. The issue is first
// seeded through seedWorkflowTree, whose default plan is then replaced, as
// TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep replaces it, and the workflow's one writer
// must put the issue where it was seeded (writesAsSeeded).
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
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Change a.", State: record.TaskRunning, Place: aAt},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Change b.", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceMerge}},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation", Agent: claim.RoleAgentName(claim.RoleImplementer)},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: string(claim.RoleImplementer), Type: "implementation",
			Agent: claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber)},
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
		if err := r.records.MarkRunStarted(ctx, tx, key, 1, key, now, true); err != nil {
			return err
		}
		for _, started := range []struct {
			task   string
			pull   *dequeueIssue
			place  record.TaskPlace
			worker supervise.Claim
			open   bool
		}{{"a", &c.a, aAt, aWorker, true}, {"b", &c.b, record.TaskPlace{Kind: record.PlaceMerge}, merger, bRuns}} {
			id := storedTaskID(t, tx, r.records, key, 1, started.task)
			branch, err := r.records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			started.pull.branch = branch
			pr := openPullRequest(*started.pull)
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
	reads := r.publishAs(t, r.cfg.Project+"-dequeued-"+c.key, c.b, c.b.head, map[string]string{"reason": "CI_FAILURE", "head_ref": c.b.branch})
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
// b's merger start waits for it, reaches the merger only with b's own merge run. After the read,
// nothing is published to the merger and the merger is not woken while a's merge runs. Then a's
// pull request merges, and once its take moved a, b's merge run opens on the merger's claim, as the
// start of b's merger opens it (workflow's StartWaitedStep, which the take's freeing of the agent
// owes under D4): the merger is woken and its session is told of b's removal once. GitHub is read
// once for the removal.
func (r *dequeueRig) removalWaitsForBsStart(t *testing.T, c twoMerges) {
	t.Helper()
	ctx := context.Background()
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
	r.publishAs(t, r.cfg.Project+"-merged-"+c.key+"-a", c.a, c.a.head, mergedKeysOn(c.a.branch, dequeueHead(7000+c.a.number)))
	r.await(t, "the take of a's merge", func() bool {
		var state string
		if err := r.pool.QueryRow(ctx, `select state from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, c.key).Scan(&state); err != nil {
			t.Fatalf("read a's state: %v", err)
		}
		return state != string(record.TaskRunning)
	})
	if delivered, resumes := r.listener.accepted(c.b.topic), resumesOf(r.rt, c.b.merger); len(delivered) != 0 || len(resumes) != 0 {
		t.Fatalf("before b's merge run opened the merger's topic was delivered %v and the runtime resumed it %d times; want neither", delivered, len(resumes))
	}
	if err := store.Transact(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		now := time.Now().UTC()
		_, err := r.records.StartRun(ctx, tx, storedTaskID(t, tx, r.records, c.key, 1, "b"), record.TaskPlace{Kind: record.PlaceMerge},
			record.RunStart{Claim: c.b.merger, StartedAt: now, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()), Task: "b",
					Kind: record.PlaceMerge, Role: string(claim.RoleMerger), Agent: string(c.b.merger), Generation: 1, StartedAt: &now}
			}})
		return err
	}); err != nil {
		t.Fatalf("open b's merge run on %s: %v", c.b.merger, err)
	}
	if !testwait.Holds(testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, func() bool { return len(resumesOf(r.rt, c.b.merger)) >= 1 }) {
		t.Fatalf("the merger %s was not woken for b's removal once b's merge run opened; the row last waited on %q",
			c.b.merger, r.lastError(t, c.key, record.OutboxKindMergeQueueRemoval))
	}
	r.registerWoken(t, c.b)
	r.listener.holds(c.b.topic)
	r.await(t, "the merger's session to be told of b's removal", func() bool {
		return len(r.listener.accepted(c.b.topic)) >= 1
	})
	r.told(t, c.b, false)
}

// mergedKeysOn is mergedKeys for a closed pull request on branch, merged into mergeCommit.
func mergedKeysOn(branch, mergeCommit string) map[string]string {
	keys := mergedKeys("closed", mergeCommit)
	keys["head_ref"] = branch
	return keys
}
