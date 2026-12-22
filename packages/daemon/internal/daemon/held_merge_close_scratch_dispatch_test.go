package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestAHeldChildsMergeWritesTestingAfterACommentOvertakesItsRead(t *testing.T) {
	t.Parallel()
	testHeldChildStatusWriteAfterAComment(t, false)
}

func TestTheSetBackOfAHeldMergedChildsDoneLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	testHeldChildStatusWriteAfterAComment(t, true)
}

// Test both writes: a counted read moves the merged child to testing, and an architect's
// premature close needs a set-back to testing even though Dispatch now shows done.
func testHeldChildStatusWriteAfterAComment(t *testing.T, setBack bool) {
	t.Helper()
	ctx := context.Background()
	baseURL, token := startScratchDispatch(t)
	root := createScratchDispatchIssue(t, baseURL, dispatch.LegionLabel)
	child := createBlockersIssue(t, baseURL, "LEGION", "Stopped child with a merged pull request", root, nil)
	setDispatchStatus(t, baseURL, root, "in_progress")
	setDispatchStatus(t, baseURL, child, "todo")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const repo, number = "acme/widgets", 43
	seedHeldMergedChildRecord(t, pool, records, root, child, repo, number, setBack)
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		ProductionCheckBound: 48 * time.Hour}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "github", "merged-43", intake.PullRequestMerged{Repo: repo, Number: number,
		MergeSHA: "5555555555555555555555555555555555555555", HeadSHA: "head-43", MergedAt: time.Now()}, engine); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying || got.Status != "todo" {
		t.Fatalf("after the merge %s stands in %s at %s, want verifying at todo before the read", child, got.Phase, got.Status)
	}
	answer := record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: child, Checks: []dispatch.CheckBlock{{
		BlockID: "c-after", When: dispatch.CheckAfterMerge,
		ComparedWith: []dispatch.CheckBasis{{Kind: dispatch.CheckBasisBranch, Branch: "main", MergeCommit: "5555555555555555555555555555555555555555"}},
		PassStands:   dispatch.PassStands{Answer: dispatch.PassStandsNo, Reason: dispatch.PassStandsReasonNoResult},
	}}}}
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "counted-child-read", intake.CloseChecksRead{
		Issue: child, Generation: 1, ReadAt: time.Now().Add(time.Second), Answer: &answer,
	}, engine); err != nil {
		t.Fatalf("apply the counted read of %s: %v", child, err)
	}

	board := dispatch.New(baseURL, dispatch.BearerTransport(token, nil))
	if setBack {
		// Put the counted read's status on Dispatch before the premature close. The event
		// under test is the architect session's own close, not a person's synthetic fact.
		setDispatchStatus(t, baseURL, child, "testing")
		before := scratchIssueOf(t, baseURL, child)
		var closed scratchIssue
		dispatchCallAs(t, baseURL, http.MethodPatch, "/api/v1/issues/"+child,
			map[string]string{"status": "done"}, &closed, asSession)
		events, err := board.EventsAfter(ctx, child, before.LastSeq)
		if err != nil {
			t.Fatalf("read the event of the architect's close: %v", err)
		}
		var closedEvent json.RawMessage
		for _, event := range events {
			if liveEventSeq(t, child, event) == closed.LastSeq {
				closedEvent = event
				break
			}
		}
		if closedEvent == nil {
			t.Fatalf("the event log does not contain the architect's close at %d", closed.LastSeq)
		}
		fact, _, err := intake.DecodeDispatchEvent("LEGION", child, closedEvent)
		done, ok := fact.(intake.DispatchIssue)
		if err != nil || !ok || done.Type != "issue.closed" || done.StatusSession() != scratchSession ||
			done.Parent != root || done.PreviousStatus != "testing" {
			t.Fatalf("decode the architect's close = %+v, %v; want its session, parent and previous testing status", fact, err)
		}
		if _, err := intake.ApplyFact(ctx, pool, "dispatch", "done", done, engine); err != nil {
			t.Fatalf("apply the architect's done: %v", err)
		}
		if got := recordOf(t, pool, records, child); got.Phase != phase.Verifying || got.Status != "testing" || got.DispatchStatus != "done" {
			t.Fatalf("after the architect's done %s stands in %s at %s with Dispatch at %s; want verifying at testing with done observed",
				child, got.Phase, got.Status, got.DispatchStatus)
		}
	}

	// A comment lands between the selected status row's read and write.
	client := &interleaving{Client: board, act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+child+"/messages", map[string]any{"body": "close-wait.md, version 1"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: board, handlers: []intake.Handler{engine},
		now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	// The child's status rows and close-wait.md uploads run as the outbox's lanes run them: oldest
	// first among those due (record's outboxInOrder holds a status row behind an older unfinished
	// one and behind an older unfinished upload), each finished before the next is read; a row that
	// answers an error is due again, as its backoff makes it.
	ran := 0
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
		if row.Kind == record.OutboxKindDispatchStatus {
			value, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode status row %d: %v", row.ID, err)
			}
			write := value.(record.StatusWrite)
			if (!setBack && write.Kind == record.OrdinaryStatusRow) || (setBack && write.Kind == record.ReassertStatusRow) {
				runner.dispatch = client
				ran++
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
	if ran == 0 {
		t.Fatalf("the outbox did not attempt the expected status write of %s (set-back: %t)", child, setBack)
	}
	if !client.done {
		t.Fatal("the comment was never made, so nothing overtook the row's read")
	}
	if got := dispatchStatusOf(t, baseURL, token, child); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the daemon's status writes ran, want testing: the record holds it in verifying", child, got)
	}
}

// The fixture holds the child's own open pull request and its stopped task.
func seedHeldMergedChildRecord(t *testing.T, pool *store.Pool, records record.Store, root, child, repo string, number int, setBack bool) {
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
		if !setBack {
			return nil
		}
		_, err = tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ($1, 'LEGION', $2, $2, 'architect', 1, $3, '', 'working', 0, 0, 0, 0)`,
			string(mustClaimToken(t, root, claim.RoleArchitect)), root, scratchSession)
		return err
	}); err != nil {
		t.Fatalf("seed the held merged child: %v", err)
	}
}
