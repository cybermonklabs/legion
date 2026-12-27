package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A comment can advance the issue's sequence between the set-back's read and write.
// An ordinary status row would leave the child at done on that retry because Dispatch
// already shows it out of the workflow.
func TestTheSetBackOfAHeldMergedChildsDoneLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	baseURL, token := startScratchDispatch(t)
	child := createScratchDispatchIssue(t, baseURL, dispatch.LegionLabel)
	setDispatchStatus(t, baseURL, child, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const root, repo, number = "LEGION-9000", "acme/widgets", 43
	const merge = "5555555555555555555555555555555555555555"
	seedHeldMergedChildRecord(t, pool, records, root, child, repo, number)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: number,
		MergeSHA: merge, HeadSHA: "head-43", MergedAt: time.Now()}, engine); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying || got.Hold != nil {
		t.Fatalf("after its merge %s stands in %s with hold %+v, want verifying without a status move", child, got.Phase, got.Hold)
	}
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, VerificationArtifactID: "verification",
		Checks: []dispatch.CheckBlock{{BlockID: "c-child", When: dispatch.CheckAfterMerge,
			ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: merge}},
			PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult}}}}}
	if _, err := intake.ApplyFact(ctx, pool, "close-read", "checks-43", intake.CloseChecksRead{
		Issue: child, Generation: 1, ReadAt: time.Now(), Answer: &answer,
	}, engine); err != nil {
		t.Fatalf("apply the counted check read: %v", err)
	}
	if got := recordOf(t, pool, records, child); got.Status != "testing" || got.Phase != phase.Verifying {
		t.Fatalf("after the counted check read %s stands in %s at %s, want verifying at testing", child, got.Phase, got.Status)
	}

	// The owning architect attempts to close the child that is already verifying.
	setDispatchStatus(t, baseURL, child, "done")
	shown, err := dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)).IssueRow(ctx, child)
	if err != nil {
		t.Fatalf("read %s: %v", child, err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "dispatch", "done", intake.DispatchIssue{Key: child, ResolvedRepo: repo, Seq: shown.LastSeq,
		Type: "issue.updated", Status: "done", Title: child, Parent: root, Rank: "V", ActorSession: "session-architect", HandedOver: true,
		StatusChanged: true}, engine); err != nil {
		t.Fatalf("apply the architect's done: %v", err)
	}
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying || got.Status != "testing" || got.DispatchStatus != "done" {
		t.Fatalf("after the architect's done %s stands in %s at %s and Dispatch showed %s; want verifying at testing with done observed",
			child, got.Phase, got.Status, got.DispatchStatus)
	}

<<<<<<< HEAD
	// A comment lands while the set-back is between its read and its request.
	client := &interleaving{Client: dispatch.New(baseURL, dispatch.BearerTransport(token, nil)), act: func() {
||||||| merged common ancestors
	// A comment lands on the child while the first status row is between its read and its request.
	client := &interleaving{Client: dispatch.New(baseURL, dispatch.BearerTransport(token, nil)), act: func() {
=======
	// A comment lands on the child while the first status row is between its read and its request.
	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
>>>>>>> refs/ft/11862-parent-sg6
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "close-wait.md, version 1"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	// The child's status rows and close-wait.md uploads run as the outbox's lanes run them: oldest
	// first among those due (record's outboxInOrder holds a status row behind an older unfinished
	// one and behind an older unfinished upload), each finished before the next is read; a row that
	// answers an error is due again, as its backoff makes it.
	sawSetBack := false
	for range 8 {
		var due []record.OutboxRow
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			due, err = records.DueRows(ctx, tx, "LEGION", child,
				[]record.OutboxKind{record.OutboxKindDispatchStatus, record.OutboxKindCloseWaitPublish}, time.Now())
			return err
		}); err != nil {
			t.Fatalf("read the due rows of %s: %v", child, err)
		}
		if len(due) == 0 {
			break
		}
		row := due[0]
		runner.dispatch = client.Client
		if row.Kind == record.OutboxKindDispatchStatus {
			var write record.StatusWrite
			if err := json.Unmarshal(row.Payload, &write); err != nil {
				t.Fatalf("decode status row %d: %v", row.ID, err)
			}
			if write.Kind == record.ReassertStatusRow && write.ObservedStatus == "done" && write.Status == "testing" {
				sawSetBack = true
				runner.dispatch = client
			}
		}
		t.Logf("%s row %d: %s", row.Kind, row.ID, row.Payload)
		row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
		if err := runner.execute(ctx, row); err != nil {
			t.Logf("%s row %d answered %v", row.Kind, row.ID, err)
			if _, err := pool.Exec(ctx, "update outbox set lease_token = null, lease_until = null where id = $1", row.ID); err != nil {
				t.Fatalf("release row %d: %v", row.ID, err)
			}
			continue
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.FinishOutbox(ctx, tx, row.ID, row.LeaseToken)
		}); err != nil {
			t.Fatalf("finish row %d: %v", row.ID, err)
		}
	}
	if !sawSetBack {
		t.Fatalf("the architect's done queued no set-back of %s", child)
	}
	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, child); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want testing: the record holds it in verifying", child, got)
	}
}

// seedHeldMergedChildRecord records root as a tree in implementing and child under it, held from
// admitted with its one task stopped before its first step, the task holding child's own branch,
// whose pull request number is open on it, and the root's architect claim as session-architect.
func seedHeldMergedChildRecord(t *testing.T, pool *store.Pool, records record.Store, root, child, repo string, number int) {
	t.Helper()
	ctx := context.Background()
	parent := root
	roles := planwords.BuiltinRoles()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: root, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1}, phase.Implementing); err != nil {
			return err
		}
		heldChild := record.Issue{Key: child, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: root, Project: "LEGION",
			Title: child, Parent: &parent, Phase: phase.Held, Hold: &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped}, HandedOver: true,
			Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "V", LastDispatchSeq: 1}
		if err := recordtest.WriteIssue(ctx, tx, records, heldChild); err != nil {
			return err
		}
		version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
			GivenBy: mustClaimToken(t, child, claim.RoleArchitect), GivenAt: time.Now()}
		tasks := []record.PlanTask{{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskStopped}}
		var steps []record.PlanStep
		for i, role := range []string{"implementer", "reviewer"} {
			steps = append(steps, record.PlanStep{Issue: child, Generation: 1, Task: "a", Position: i + 1, Role: role, Type: roles[role].Type, Agent: claim.Agent(role)})
		}
		if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, child, 1)
		if err != nil {
			return err
		}
		task, ok := stored.TaskOf("a")
		if !ok {
			return fmt.Errorf("the plan of %s holds no task a", child)
		}
		if _, err := records.AssignTaskBranch(ctx, tx, task.ID); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, heldChild, phase.Held); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: child, Repo: repo, Number: number,
			Branch: claim.IssueBranch(child), Base: "main", HeadSHA: "head-43", Failing: []string{}, MergeState: record.MergeStateClean}); err != nil {
			return err
		}
		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			return err
		}
		architect, err := claim.NewToken(project, root, claim.RoleArchitect)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'LEGION', $2, $2, 'architect', 1, 'session-architect', '', 'working', 0, 0, 0, 0)`, string(architect), root)
		return err
	}); err != nil {
		t.Fatalf("seed the held merged child: %v", err)
	}
}
