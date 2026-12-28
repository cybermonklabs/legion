package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestConflictNoticeWaitsForThePhaseOwner: a confirmed conflict on the pull request is told to the
// phase owner only once a session of the owner's launch holds its role, it is told again once at
// each later launch of that owner, and a head move drops a notice still queued. The tester's work
// comes by task launch (conflictTaskRig): its task names the tester as its agent, so the task
// worker's claim is the owner the workflow addresses the notice to. A relaunch is the death of the
// task process and the task reconcile's come-back (relaunchConflictRecipient), not an operator
// stop and asked retry of a phase claim.
func TestConflictNoticeWaitsForThePhaseOwner(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	f, runner, engine, pool := conflictTaskRig(t, publisher)
	owner := mustClaimToken(t, custodyTestIssue, claim.RoleTester)
	topic := notify.RoleTopicPrefix + string(owner)
	publisher.setAbsent(topic)
	read := intake.PullRequestMergeability{Repo: secondDeathRepo, Number: secondDeathPull, Base: "main", HeadSHA: secondDeathHead,
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	drainAt(t, runner, 0, "the conflict was confirmed before Dispatch granted the tester's task")
	if attempts, delivered := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published %d times (%+v) before the tester's task was launched", attempts, delivered)
	}

	f.grant(readyTaskText, 5)
	granted := &f.snapshot.Attempts[len(f.snapshot.Attempts)-1]
	granted.Definition.Role, granted.Definition.Agent = string(claim.RoleTester), string(claim.RoleTester)
	f.pass("start the tester's first launch")
	if first := f.latest(); first.Launch != 1 || first.Claim != owner || first.ProcessLocator == nil {
		t.Fatalf("first launch = %+v, want launch 1 of the testing phase's owner %s started", first, owner)
	}
	m, unpin, found, err := f.issue.sup.MachineOf(f.ctx, owner)
	if err != nil || !found {
		t.Fatalf("load the tester's machine: found=%t err=%v", found, err)
	}
	t.Cleanup(unpin)
	f.worker, f.m = owner, m
	drainAt(t, runner, time.Minute, "the tester's first launch has not registered a session")
	if attempts, delivered := publisher.snapshot(); attempts != 0 {
		t.Fatalf("published %d times (%+v) before the tester's launch registered a session", attempts, delivered)
	}

	f.ready(readyTaskSession)
	publisher.setAbsent()
	publisher.holdBy(func() string { return f.m.Claim().Session })
	f.pass("deliver the tester's task to its first launch")
	drainAt(t, runner, 4*time.Minute, "the tester's first launch holds the role")
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-repeat", read, engine)
	drainAt(t, runner, 8*time.Minute, "another read of the same conflict")
	want := record.ConflictNotice(&record.PullRequest{Repo: secondDeathRepo, Number: secondDeathPull, HeadSHA: secondDeathHead, Base: "main"})
	if notices := conflictNoticesOf(publisher, want); len(notices) != 1 || notices[0].topic != topic || notices[0].holder != readyTaskSession {
		t.Fatalf("conflict notices %+v, want one to the tester once its session holds the role", notices)
	}

	relaunchConflictRecipient(f)
	drainAt(t, runner, 12*time.Minute, "the tester's second launch holds the role")
	drainAt(t, runner, 16*time.Minute, "the second launch has already been told")
	if notices := conflictNoticesOf(publisher, want); len(notices) != 2 || notices[1].topic != topic || notices[1].holder != readyTaskSession {
		t.Fatalf("conflict notices %+v, want one at each of the tester's two launches", notices)
	}

	// A turn of the task ends unproven, so the next death is the claim's only death since a turn
	// ended and does not spend its launch budget (supervise/budgets.go chargeDeath).
	f.work("")
	relaunchConflictRecipient(f)
	applyFact(t, pool, "github", "head-replaced", intake.PullRequestSynchronized{
		Repo: read.Repo, Number: read.Number, Branch: "legion/" + custodyTestIssue, Base: read.Base, HeadSHA: "sha-2", Before: read.HeadSHA,
	}, engine)
	drainAt(t, runner, 20*time.Minute, "the queued conflict no longer applies")
	if notices := conflictNoticesOf(publisher, want); len(notices) != 2 {
		t.Fatalf("conflict notices %+v after the head moved, want no stale notice", notices)
	}
}

// relaunchConflictRecipient ends the tester's task process and runs the task reconcile's come-back
// (taskReadyRig.comeBack): the pass that starts the task's next launch, the ready of its process in
// the tester's session, and the pass after that ready.
func relaunchConflictRecipient(f *taskReadyRig) {
	f.t.Helper()
	f.die(false)
	f.comeBack(readyTaskSession)
}

func TestUndeliveredConflictNoticeFollowsThePhase(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return runner.records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: mustClaimToken(t, key, claim.RoleTester)})
	}); err != nil {
		t.Fatalf("record the tester's phase: %v", err)
	}
	seedEntryRun(t, pool, key, claim.RoleTester, record.RunEntry{Entry: 1}, time.Time{})
	publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, key, claim.RoleTester)))
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	applyCompletion(t, pool, "tester-passed", intake.HandoffComplete{Issue: key, Generation: 1, Role: claim.RoleTester,
		Claim: mustClaimToken(t, key, claim.RoleTester), Commit: read.HeadSHA, Verdict: "pass", Summary: "tested", HandoffRecord: "test-1", HandoffVersion: 1}, engine)
	if recorded, err := issueRecord(ctx, pool, runner.records, key, ""); err != nil || recorded.issue == nil || recorded.issue.Phase != phase.Reviewing {
		t.Fatalf("issue after the tester's pass: %+v, %v; want reviewing", recorded.issue, err)
	}

	token := launchedClaim(t, sup, key, key, claim.RoleReviewer)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the reviewer has no claim")
	}
	publisher.holdBy(func() string { return machine.Claim().Session })
	drainAt(t, runner, 4*time.Minute, "the reviewer owns the conflicting head")
	_, delivered := publisher.snapshot()
	want := record.ConflictNotice(&record.PullRequest{Repo: read.Repo, Number: read.Number, HeadSHA: read.HeadSHA, Base: read.Base})
	var topics []string
	for _, message := range delivered {
		if strings.HasPrefix(message.message, want+"\n\n") {
			topics = append(topics, message.topic)
		}
	}
	if len(topics) != 1 || topics[0] != notify.RoleTopicPrefix+string(token) {
		t.Fatalf("conflict notice topics = %v, want one to the new phase owner", topics)
	}
}

func TestConflictNoticeReplaysWhenTheFirstDeliveryNamesNoHolder(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, sup, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	token := launchedClaim(t, sup, key, key, claim.RoleTester)
	machine, ok := sup.Machine(token)
	if !ok {
		t.Fatal("the tester has no claim")
	}
	calls := 0
	publisher.holdBy(func() string {
		calls++
		if calls == 1 {
			return ""
		}
		return machine.Claim().Session
	})
	read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
		Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
		ReadAt: time.Now().Add(-2 * time.Minute)}
	applyFact(t, pool, "github", "conflict-first", read, engine)
	read.ReadAt = read.ReadAt.Add(time.Minute)
	applyFact(t, pool, "github", "conflict-second", read, engine)
	drainAt(t, runner, 4*time.Minute, "the first publish named no holder")
	drainAt(t, runner, 8*time.Minute, "the current launch received the replay")
	_, delivered := publisher.snapshot()
	if len(delivered) != 2 || delivered[0].holder != "" || delivered[1].holder != machine.Claim().Session ||
		delivered[0].topic != notify.RoleTopicPrefix+string(token) || delivered[1].topic != delivered[0].topic {
		t.Fatalf("publishes = %+v, want an unnamed holder followed by one delivery to the current tester", delivered)
	}
}

func TestConflictNoticeRequeuesAfterTheSameHeadConflictsAgain(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	publisher := &holderPublisher{}
	runner, _, pool, _ := conflictNoticeRunner(t, publisher)
	engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	first := time.Now().Add(-5 * time.Minute)
	for i, step := range []struct {
		id        string
		mergeable record.Mergeability
		state     record.MergeState
	}{
		{"first-read", record.MergeabilityConflicting, record.MergeStateDirty},
		{"confirmed", record.MergeabilityConflicting, record.MergeStateDirty},
		{"cleared", record.MergeabilityMergeable, record.MergeStateClean},
		{"conflicting-again", record.MergeabilityConflicting, record.MergeStateDirty},
		{"confirmed-again", record.MergeabilityConflicting, record.MergeStateDirty},
	} {
		applyFact(t, pool, "github", step.id, intake.PullRequestMergeability{
			Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1", ReadAt: first.Add(time.Duration(i) * time.Minute),
			Mergeable: step.mergeable, MergeState: step.state,
		}, engine)
		if step.id == "cleared" {
			drainAt(t, runner, 4*time.Minute, "the head no longer conflicts")
			if rows := roleMessageRows(t, pool, key); len(rows) != 0 {
				t.Fatalf("messages after conflict cleared = %+v, want none", rows)
			}
		}
	}
	if rows := roleMessageRows(t, pool, key); len(rows) != 1 {
		t.Fatalf("messages after conflict returned = %+v, want one", rows)
	}
}

// conflictNoticesOf returns, in order, each publish of the conflict notice want.
func conflictNoticesOf(publisher *holderPublisher, want string) []outboxPublish {
	_, delivered := publisher.snapshot()
	var notices []outboxPublish
	for _, published := range delivered {
		if published.message == want {
			notices = append(notices, published)
		}
	}
	return notices
}

// conflictTaskRig is the task workflow's rig for a conflict notice. LEGION-209 stands at testing
// with its open pull request (the pull request the task's Dispatch placement names), the outbox
// publishes through publisher, and the workflow engine reads the GitHub facts. The tester's work
// comes by task launch through taskReadyRig's grant, pass, ready, die and comeBack, on the same
// database and supervisor as the outbox. The supervisor reports each durable state to the workflow
// runtime as the daemon wires it (workflow_supervision_attach.go), with a lifetime, so a task
// claim's ready takes the task path (task_launch_observation.go). runnerOn also seeds LEGION-208,
// which no fact here reads.
func conflictTaskRig(t *testing.T, publisher outboxNotices) (*taskReadyRig, *outbox, *workflow.Engine, *store.Pool) {
	t.Helper()
	ctx := t.Context()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	runner, _ := runnerOn(t, pool, records, phase.Implementing, "in_progress", publisher, quietLogger())
	putOutboxIssue(t, pool, records, record.Issue{Key: custodyTestIssue, Repo: secondDeathRepo, DefaultBranch: "main",
		GitHubRepo: secondDeathRepo, Project: "LEGION", Tree: custodyTestIssue, Title: "Workflow", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 5})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: custodyTestIssue,
			Repo: secondDeathRepo, Number: secondDeathPull, Branch: "legion/" + custodyTestIssue, HeadSHA: secondDeathHead,
			HeadUpdatedAt: time.Now(), Failing: []string{}, CheckRuns: []record.AttemptRun{}, Base: "main"})
	}); err != nil {
		t.Fatalf("seed the pull request of %s: %v", custodyTestIssue, err)
	}
	issue := readIssue(t, pool, custodyTestIssue)
	issue.Phase, issue.Status = phase.Testing, "testing"
	putOutboxIssue(t, pool, records, *issue)
	st := outboxTreeStore(t, pool, custodyTestIssue)

	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = specs{project: r.project, stateDir: t.TempDir(), prompts: composer}
	runner.supervisor = r.sup

	engine := workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	placement := report.Placement{Workspace: "worktree", PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &readyTaskDispatch{store: st, placement: placement,
		confirmed: map[claim.TaskLaunch]report.Binding{}, receipts: map[claim.TaskLaunch]*report.Receipt{}}
	w := &workflowRuntime{pool: pool, records: records, engine: engine, handlers: []intake.Handler{engine}, log: quietLogger(), life: ctx,
		bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: runner}
	r.sup.OnDurableState(w.claimDurableState)
	f := &taskReadyRig{t: t, ctx: ctx, st: st, issue: r, w: w, client: client, clock: clock, conn: fake.NewConn()}
	f.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	return f, runner, engine, pool
}
