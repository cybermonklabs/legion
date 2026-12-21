package daemon

import (
	"context"
	"fmt"
	"path/filepath"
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
)

// TestAMergeQueueRemovalReachesTheMergerOfItsOwnTask holds that a pull request GitHub takes out of
// the merge queue reaches the merger of the task whose pull request it is, and no other worker of
// the issue, where the issue's plan holds two tasks, a and b, that each merge by themselves. b
// stands at its merge, its merger's run open and naming b's own pull request at the head the
// record holds; GitHub removes that pull request from the queue for a reason that is no merge
// (`CI_FAILURE`) and answers it open. The daemon reads it once, wakes b's released merger, and
// tells it once, with the message record.MergeQueueRemoval builds; a's worker is neither woken nor
// published to, and no phase moves. It runs on TestADequeuedPullRequestReachesItsMerger's rig.
//
// Each row holds one boundary, and its control, the old rule restored at that boundary alone,
// fails that row alone:
//
//  1. a runs at its implementer's step, so the issue stands in implementing, the phase of its
//     least finished work, while b's merge is live. The merging rule judges b's pull request by b's
//     own standing (workflow.MergingAt); its control, that rule's test of the issue's phase
//     (`issue.Phase != phase.Merging`), drops the removal, and b's merger is never told. Only b's
//     merge run is open on the merger's role, so a lookup of the role's worker finds b's merger.
//  2. a and b each stand at their merge, the issue in merging, each merge run on a claim of its
//     own: a's on the merger's own claim, b's on a second agent's numbered claim. Every merge the
//     workflow starts now runs on the merger's own claim (record.StepRunClaim), where the role's
//     worker and the task's are one claim; this stored state is where they differ, as
//     workflow.RoleWorker's refusal of a role whose open runs name two claims foresees. The
//     removal's row reads the pull request's task first and tells the claim of that task's merge
//     run; its control, the issue's worker of the merger's role read before the pull request
//     (workerToken), meets that refusal, and b's merger is never told.
//
// The merging rule's reader of the one pull request of a single merge (MergeRunPullRequestRow),
// restored, finds none for two tasks that merge, and fails both rows.
func TestAMergeQueueRemovalReachesTheMergerOfItsOwnTask(t *testing.T) {
	t.Parallel()
	rig := newDequeueRig(t)
	beside := rig.seedTwoMerges(t, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, claim.RoleAgentName(claim.RoleMerger))
	twoMergers := rig.seedTwoMerges(t, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge},
		claim.NumberedAgentName(claim.RoleMerger, claim.FirstAgentNumber))
	rig.boot(t)

	t.Run("b's merger is told while a stands at its step", func(t *testing.T) {
		rig.removalReachesB(t, beside)
	})

	t.Run("b's merger is told while a's merger works a's merge on a claim of its own", func(t *testing.T) {
		rig.removalReachesB(t, twoMergers)
	})
}

// twoMerges is one row's issue: its key, the phase it was seeded in, and a's and b's pull
// requests, each as the stand-ins serve it and with the claim whose topic the row reads: a's
// worker on a's, b's merger on b's.
type twoMerges struct {
	key     string
	stands  phase.Phase
	a, b    dequeueIssue
	bBranch string
}

// seedTwoMerges records, before the boot, one issue standing in stands whose plan holds a and b,
// each an implementer's step that needs nothing, so each merges by itself (plan.Merging). a runs
// at aAt, under its implementer at a step and under the merger's own claim at its merge; b runs at
// its merge, under bMerger's claim. Each runs on the branch its first start gave it, with its own
// pull request open there, which its open run names. Both workers are released, as in seed. The
// issue is first seeded through seedWorkflowTree, whose default plan is then replaced, as
// TestAReleaseArmsABackstopForTheWorkerOfEachRunningStep replaces it, and the workflow's one
// writer must put the issue where it was seeded (writesAsSeeded).
func (r *dequeueRig) seedTwoMerges(t *testing.T, stands phase.Phase, aAt record.TaskPlace, bMerger claim.Agent) twoMerges {
	t.Helper()
	index := len(r.issues) + 1
	key := r.cfg.Project + "-" + strconv.Itoa(index)
	aRole := claim.RoleImplementer
	if aAt.Kind == record.PlaceMerge {
		aRole = claim.RoleMerger
	}
	aWorker := r.claim(t, key, aRole, supervise.StateSuspended)
	bWorker := r.agentClaim(t, key, claim.RoleMerger, bMerger)
	seedWorkflowTree(t, r.cfg.PostgresDSN, r.project, startedAgainIssue(r.cfg, key, key, stands), aWorker, bWorker)

	c := twoMerges{key: key, stands: stands,
		a: dequeueIssue{key: key, number: 300 + index, head: dequeueHead(300 + index), merger: aWorker.Token},
		b: dequeueIssue{key: key, number: 301 + index, head: dequeueHead(301 + index), merger: bWorker.Token}}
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
		for _, started := range []struct {
			task   string
			pull   dequeueIssue
			place  record.TaskPlace
			worker supervise.Claim
		}{{"a", c.a, aAt, aWorker}, {"b", c.b, record.TaskPlace{Kind: record.PlaceMerge}, bWorker}} {
			id := storedTaskID(t, tx, r.records, key, 1, started.task)
			branch, err := r.records.AssignTaskBranch(ctx, tx, id)
			if err != nil {
				return err
			}
			if started.task == "b" {
				c.bBranch = branch
			}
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
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: started.task, Step: step, Kind: started.place.Kind, Role: string(started.worker.Role),
						Agent: string(started.worker.Token), Generation: 1, StartedAt: &now}
				}}); err != nil {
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

// agentClaim is claim's released claim of role on key under agent's name, the claim of a second
// agent of a role (claim.NumberedAgentName), with a session of its own.
func (r *dequeueRig) agentClaim(t *testing.T, key string, role claim.Role, agent claim.Agent) supervise.Claim {
	t.Helper()
	held := r.claim(t, key, role, supervise.StateSuspended)
	token, err := claim.AgentToken(r.project, key, agent)
	if err != nil {
		t.Fatal(err)
	}
	held.Token, held.Session = token, "ses_"+string(agent)+"_"+key
	held.SessionFile = filepath.Join(r.cfg.StateDir, key+"-"+string(agent)+".jsonl")
	return held
}

// removalReachesB publishes GitHub's removal of b's pull request from the merge queue, with a
// reason that is no merge, and holds that b's merger alone is woken and told: the workflow queues
// the read rather than dropping the removal, which fails the row naming why; b's released merger
// is woken, or the row fails naming what the removal's row last waited on; once its session holds
// the role it is told once; GitHub is read once; the issue stands where it was seeded; and a's
// worker is neither woken nor published to.
func (r *dequeueRig) removalReachesB(t *testing.T, c twoMerges) {
	t.Helper()
	reads := r.publishAs(t, r.cfg.Project+"-dequeued-"+c.key, c.b, c.b.head, map[string]string{"reason": "CI_FAILURE", "head_ref": c.bBranch})
	r.await(t, "the workflow's judgement of the removal of b's pull request", func() bool {
		return len(r.logged(t, dequeueReadQueued, c.key))+len(r.logged(t, dequeueReadDropped, c.key)) > 0
	})
	if dropped := r.logged(t, dequeueReadDropped, c.key); len(dropped) != 0 {
		t.Fatalf("the workflow dropped the removal of b's pull request #%d: %v; want its read queued, since b stands at its merge at that head",
			c.b.number, dropped[0]["why"])
	}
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
