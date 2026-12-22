package daemon

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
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
//  3. a runs its merge, holding the merger's agent, and b's implementer completes b's step, so b
//     enters its merge and its merger's start waits for that agent. The removal is read once and
//     kept for b's one owed merger start: nothing is published to the merger and the merger is not
//     woken while it works a's merge. Once a's pull request merges and b's merger starts, that
//     start's session is told of b's removal once. Its control, a delivery to the claim that holds
//     the merger's agent now, tells the merger of b's removal while it works a's merge, inside the
//     quiet window.
//
// It runs on TestADequeuedPullRequestReachesItsMerger's rig.
func TestAMergeQueueRemovalReachesTheMergerOfItsOwnTask(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	beside := rig.seedTwoMerges(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, false, record.TaskPlace{Kind: record.PlaceMerge})
	held := rig.seedTwoMerges(t, phase.Merging, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, true, record.TaskPlace{Kind: record.PlaceMerge})
	waits := rig.seedTwoMerges(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceMerge}, false, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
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
// b's merger on b's), the branch each runs on, and the claim of b's implementer.
type twoMerges struct {
	key              string
	stands           phase.Phase
	a, b             dequeueIssue
	aBranch, bBranch string
	bImplementer     claim.Token
}

// seedTwoMerges records, before the boot, one issue standing in stands whose plan holds a and b,
// each an implementer's step that needs nothing, so each merges by itself (plan.Merging). a runs at
// aAt, held there where aHeld says so, and b runs at bAt, each under its implementer at its step
// (a's the role's own agent, b's its second, implementer-2) and under the merger's claim at its
// merge, its run open. The run walks each task's retro beside its merge, as a run this release
// starts does (record.Store.MarkRunStarted), so a task's line ends at its merge. Each task runs on
// the branch its first start gave it, with its own pull request open there, which its runs name.
// Every claim is released, as in seed. The issue is first seeded through seedWorkflowTree, whose
// default plan is then replaced, as
// TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep replaces it, and the workflow's one writer
// must put the issue where it was seeded (writesAsSeeded).
func (r *dequeueRig) seedTwoMerges(t *testing.T, stands phase.Phase, aAt record.TaskPlace, aHeld bool, bAt record.TaskPlace) twoMerges {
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

	bImplementer, err := claim.AgentToken(r.project, key, claim.NumberedAgentName(claim.RoleImplementer, claim.FirstAgentNumber))
	if err != nil {
		t.Fatal(err)
	}
	bWorker := merger
	if bAt.Kind == record.PlaceStep {
		bWorker = supervise.Claim{Token: bImplementer, Role: claim.RoleImplementer}
	}
	c := twoMerges{key: key, stands: stands, bImplementer: bImplementer,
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
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Change b.", State: record.TaskRunning, Place: bAt},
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
			pull   dequeueIssue
			place  record.TaskPlace
			worker supervise.Claim
			branch *string
		}{{"a", c.a, aAt, aWorker, &c.aBranch}, {"b", c.b, bAt, bWorker, &c.bBranch}} {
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
			if _, err := r.records.StartRun(ctx, tx, id, started.place, record.RunStart{Claim: started.worker.Token, StartedAt: now,
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(ref.Issue(), ref.Generation(), ref.Place(), ref.Starts()),
						Task: started.task, Step: step, Kind: started.place.Kind, Role: string(started.worker.Role),
						Agent: string(started.worker.Token), Generation: 1, StartedAt: &now}
				}}); err != nil {
				return err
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
// b waits for it, reaches the merger only with b's own merger start. b's implementer completes its
// step at b's head, as its completion route applies the fact, so b enters its merge, and its
// merger's start waits for the agent a's merge holds (record.StepWaitAgent). After the read, nothing
// is published to the merger and the merger is not woken while a's merge runs; once a's pull
// request merges, the merger is woken for b's start, and its session is told of b's removal once,
// after b's merge run opened. GitHub is read once for the removal.
func (r *dequeueRig) removalWaitsForBsStart(t *testing.T, c twoMerges) {
	t.Helper()
	if result, err := complete(t, context.Background(), r.pool, "implemented-b-"+c.key, intake.HandoffComplete{Generation: 1, Issue: c.key,
		Role: claim.RoleImplementer, Claim: c.bImplementer, Task: "b", Summary: "implemented b", Commit: c.b.head,
		HandoffRecord: "impl-b-" + c.key, HandoffVersion: 1}, r.engine); err != nil || result.Refusal != nil {
		t.Fatalf("b's implementer's completion at %s = %+v, %v; want it taken", c.b.head, result.Refusal, err)
	}
	var state, kind, wait string
	var openRuns []string
	read := func() bool {
		ctx := context.Background()
		if err := r.pool.QueryRow(ctx, `select state, running_kind, step_wait from plan_tasks where issue = $1 and generation = 1 and task = 'b'`,
			c.key).Scan(&state, &kind, &wait); err != nil {
			t.Fatalf("read b's row: %v", err)
		}
		rows, err := r.pool.Query(ctx, `select task || '/' || kind || '/' || claim from step_starts where issue = $1 and generation = 1 and run = 'open' order by task, kind`, c.key)
		if err != nil {
			t.Fatalf("read the open runs of %s: %v", c.key, err)
		}
		defer rows.Close()
		openRuns = openRuns[:0]
		for rows.Next() {
			var run string
			if err := rows.Scan(&run); err != nil {
				t.Fatal(err)
			}
			openRuns = append(openRuns, run)
		}
		return kind == string(record.PlaceMerge) && wait == string(record.StepWaitAgent)
	}
	if !testwait.Holds(testwait.Bounded(t, dequeueWait, time.Second), dequeuePoll, read) {
		t.Fatalf("after b's implementer's completion b stands %s at %q waiting for %q, with the open runs %v; want b at its merge waiting for the merger's agent, which a's merge holds",
			state, kind, wait, openRuns)
	}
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
