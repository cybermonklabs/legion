package daemon

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/issuelock"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type forwardMergeDispatch struct {
	outboxDispatch
	calls  atomic.Int32
	answer dispatch.ForwardMergeAnswer
	err    error
}

func (d *forwardMergeDispatch) ForwardMerges(_ context.Context, _, _, _, _ string) (dispatch.ForwardMergeAnswer, error) {
	d.calls.Add(1)
	return d.answer, d.err
}

func TestOutboxForwardMergeReadCompletesRemoteNotReadAndAppliesCleanIdempotently(t *testing.T) {
	t.Parallel()
	const (
		baseSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		pushedHead   = "2222222222222222222222222222222222222222"
	)

	seedPending := func(t *testing.T, pool *store.Pool, records record.Store, pending record.ForwardMergeRead) record.OutboxRow {
		t.Helper()
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{
				Key: "LEGION-208", Project: "LEGION", Tree: "LEGION-208", Repo: "acme/widgets",
				GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "forward read",
				Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "U", LastDispatchSeq: 1,
			}, phase.Merging); err != nil {
				return err
			}
			return records.PutPullRequest(ctx, tx, record.PullRequest{
				State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "acme/widgets", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: pushedHead, Failing: []string{},
				ForwardRead: &record.ForwardRead{ForwardMergeRead: pending},
			})
		}); err != nil {
			t.Fatalf("seed pending forward-merge read: %v", err)
		}
		return leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", pending, time.Now().UTC()))
	}

	readStored := func(t *testing.T, pool *store.Pool, records record.Store) *record.ForwardRead {
		t.Helper()
		var got *record.ForwardRead
		if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
			pr, err := records.PullRequestByNumber(ctx, tx, "acme/widgets", 42)
			if err != nil {
				return err
			}
			if pr != nil {
				got = pr.ForwardRead
			}
			return nil
		}); err != nil {
			t.Fatalf("read stored pull request: %v", err)
		}
		return got
	}

	t.Run("older Dispatch 404 records not read and completes the row without retrying", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		pending := record.ForwardMergeRead{
			ID: "obs-404", Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 42,
			BaseBranch: "main", From: approvedHead, Head: pushedHead,
		}
		row := seedPending(t, pool, records, pending)
		client := &forwardMergeDispatch{
			err: &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no route for GET /api/v2/repositories/acme/widgets/forward-merge"},
		}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
		runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("execute on older Dispatch 404 = %v, want nil so remote not-read does not retry endlessly", err)
		}
		if client.calls.Load() != 1 {
			t.Fatalf("Dispatch calls = %d, want 1", client.calls.Load())
		}
		stored := readStored(t, pool, records)
		if stored == nil || stored.Answer == nil || stored.Answer.Read || stored.Answer.Reason == "" || stored.Clean {
			t.Fatalf("stored read = %+v, want recorded not-read with reason", stored)
		}
	})

	t.Run("missing approved From records not read without calling Dispatch", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		pending := record.ForwardMergeRead{
			ID: "obs-no-from", Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 42,
			BaseBranch: "main", From: "", Head: pushedHead,
		}
		row := seedPending(t, pool, records, pending)
		client := &forwardMergeDispatch{}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
		runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("execute with empty From = %v, want nil", err)
		}
		if client.calls.Load() != 0 {
			t.Fatalf("Dispatch calls = %d, want 0 without an authoritative From", client.calls.Load())
		}
		stored := readStored(t, pool, records)
		if stored == nil || stored.Answer == nil || stored.Answer.Read || stored.Answer.Reason == "" || stored.Clean {
			t.Fatalf("stored read = %+v, want not-read recorded with reason", stored)
		}
	})

	t.Run("clean answer records once and replaying the same delivery is idempotent", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		pending := record.ForwardMergeRead{
			ID: "obs-clean", Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 42,
			BaseBranch: "main", From: approvedHead, Head: pushedHead,
		}
		row := seedPending(t, pool, records, pending)
		cleanAnswer := dispatch.ForwardMergeAnswer{
			Read: true, Base: baseSHA, From: approvedHead, To: pushedHead,
			ForwardMergeOnly: true, ConflictMerges: []string{},
		}
		client := &forwardMergeDispatch{answer: cleanAnswer}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
		runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("first execute = %v", err)
		}
		want := record.ForwardRead{ForwardMergeRead: pending, Answer: &cleanAnswer, Clean: true}
		if got := readStored(t, pool, records); got == nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("stored read = %+v, want %+v", got, want)
		}
		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("replayed execute = %v", err)
		}
		if client.calls.Load() != 1 {
			t.Fatalf("Dispatch calls after replay = %d, want 1", client.calls.Load())
		}
	})

	for _, tc := range []struct {
		name, body string
		retried    bool
	}{
		{name: "a Carry read answered without base_merges_only is retried", body: `"forward_merge_only":false`, retried: true},
		{name: "control: a Carry read answered with base_merges_only false is recorded", body: `"forward_merge_only":false,"base_merges_only":false`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			pending := record.ForwardMergeRead{
				ID: "obs-carry", Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 42,
				BaseBranch: "main", From: approvedHead, Head: pushedHead, Carry: true,
			}
			row := seedPending(t, pool, records, pending)
			var answer dispatch.ForwardMergeAnswer
			if err := json.Unmarshal([]byte(`{"read":true,"base":"`+baseSHA+`","from":"`+approvedHead+`","to":"`+pushedHead+
				`","conflict_merges":["`+pushedHead+`"],`+tc.body+`}`), &answer); err != nil {
				t.Fatal(err)
			}
			client := &forwardMergeDispatch{answer: answer}
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
			runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}

			err := runner.execute(t.Context(), row)
			stored := readStored(t, pool, records)
			if tc.retried {
				if err == nil || stored == nil || stored.Answer != nil {
					t.Fatalf("execute = %v, stored read = %+v; want an error the outbox retries and the read still pending", err, stored)
				}
				return
			}
			if err != nil || stored == nil || stored.Answer == nil || !stored.Answer.Read {
				t.Fatalf("execute = %v, stored read = %+v; want the answer recorded", err, stored)
			}
		})
	}
}

const (
	basePushIssue      = "CAPTURE-1"
	basePushRepo       = "acme/widgets"
	basePushPR         = 86
	basePushTask       = "input"
	basePushJoinedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	basePushPullHead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	basePushNewBase    = "cccccccccccccccccccccccccccccccccccccccc"
	basePushEventID    = "push-onto-main"
	basePushReadSQL    = `select payload from outbox where issue = $1 and kind = $2`
)

func seedBasePushForwardRead(t *testing.T, pool *store.Pool, records record.Store) {
	t.Helper()
	seedBasePushForwardReadOf(t, pool, records, basePushIssue, basePushPR)
}

func seedBasePushForwardReadOf(t *testing.T, pool *store.Pool, records record.Store, key string, number int) {
	t.Helper()
	const repo, task = basePushRepo, basePushTask
	const joinedHead, pullHead = basePushJoinedHead, basePushPullHead
	ctx := t.Context()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := seedIssueAt(ctx, tx, records, record.Issue{
			Key: key, Tree: key, Project: "CAPTURE", Repo: repo, GitHubRepo: repo, DefaultBranch: "main",
			Title: "Waiting for a forward read", Generation: 1, Status: "retro", Rank: "U",
		}, phase.Merging)
		if err != nil {
			return err
		}
		if err := records.MarkRunStarted(ctx, tx, key, issue.Generation, key, time.Now().UTC(), true); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		merging, ok := stored.TaskOf(planwords.DefaultTask)
		if !ok {
			return errors.New("the seed has no merging task")
		}
		version := stored.Version
		version.Version++
		merging.PlanVersion, merging.Needs = version.Version, []string{task}
		input := record.PlanTask{Issue: key, Generation: issue.Generation, Task: task, PlanVersion: version.Version,
			BlockText: "Implement the input.", State: record.TaskPassed, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1},
			Counts: record.ReturnCounts{Pass: 1}}
		steps := append(stored.Steps[merging.Task], record.PlanStep{Issue: key, Generation: issue.Generation, Task: task,
			Position: 1, Role: "implementer", Type: planwords.TypeImplementation, Agent: "implementer"})
		if err := records.PutPlan(ctx, tx, version, []record.PlanTask{merging, input}, steps); err != nil {
			return err
		}
		inputID, err := recordtest.TaskOf(ctx, tx, records, key, issue.Generation, task)
		if err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, inputID)
		if err != nil {
			return err
		}
		if err := records.SetPassedHead(ctx, tx, key, issue.Generation, task, joinedHead); err != nil {
			return err
		}
		joined := record.ReadAnswered(map[string]string{record.HeadReadKey(task): joinedHead}, task, nil)
		if err := records.SetJoinedHeads(ctx, tx, key, issue.Generation, task, joinedHead, joined); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: key, Repo: repo, Number: number, Branch: branch, Base: "main", HeadSHA: pullHead, State: record.PullRequestOpen,
			Generation: int64(issue.Generation), Failing: []string{}, Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
		})
	}); err != nil {
		t.Fatalf("seed the waiting task: %v", err)
	}
}

func checkBasePushForwardRead(t *testing.T, when string, payload []byte) {
	t.Helper()
	var got record.ForwardMergeRead
	if err := json.Unmarshal(payload, &got); err != nil {
		t.Fatalf("%s: decode the forward read: %v", when, err)
	}
	want := record.ForwardMergeRead{ID: got.ID, Generation: 1, Task: basePushTask, Repo: basePushRepo, Number: basePushPR,
		BaseBranch: "main", From: basePushJoinedHead, Head: basePushPullHead, Carry: true}
	if got.ID == "" || got != want {
		t.Fatalf("%s: forward read = %+v, want %+v with a nonempty ID", when, got, want)
	}
}

func checkBasePushForwardReadControl(t *testing.T, w *workflowRuntime, records record.Store) {
	t.Helper()
	ctx, pool := t.Context(), w.pool
	const key, kind = basePushIssue, record.OutboxKindForwardMergeRead
	rollback := errors.New("roll back the direct settlement control")
	events := workflowcore.NewEvents(w.runner, workflowcore.New(records, w.engine))
	if err := store.TransactScoped(ctx, pool, "check the forward read owed by the fixture", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := events.Settle(ctx, tx, key, "forward-read-control"); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(ctx, basePushReadSQL, key, string(kind)).Scan(&payload); err != nil {
			return fmt.Errorf("direct settlement of the fixture must queue a forward read: %w", err)
		}
		checkBasePushForwardRead(t, "direct settlement control", payload)
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("check the direct settlement control: %v", err)
	}
	if got := outboxRowsOfKind(t, pool, key, kind); got != 0 {
		t.Fatalf("before the base push the outbox holds %d forward reads, want none", got)
	}
}

func basePushForwardReadFact() intake.BasePush {
	return intake.BasePush{Repo: basePushRepo, Branch: "main", After: basePushNewBase}
}

func drainBasePushOutbox(t *testing.T, w *workflowRuntime) {
	t.Helper()
	ctx := t.Context()
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine, runner.issueLocks = w.engine, &issuelock.Locks{}
	rows, err := runner.listDue(ctx, "", nil, runner.now().UTC())
	if err != nil {
		t.Fatalf("list due outbox rows: %v", err)
	}
	for _, row := range rows {
		if row.Kind == record.OutboxKindForwardMergeRead || row.Kind == record.OutboxKindBaseMergeRead {
			continue
		}
		if err := runner.runRow(ctx, row); err != nil {
			t.Fatalf("run due outbox row %d (%s): %v", row.ID, row.Kind, err)
		}
	}
}

func TestABasePushSettlesLaterIssuesWhenAnEarlierIssueCannotSettle(t *testing.T) {
	t.Parallel()
	const laterIssue, laterPull = "CAPTURE-2", 87
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedBasePushForwardRead(t, pool, records)
	seedBasePushForwardReadOf(t, pool, records, laterIssue, laterPull)
	w := readRuntime(pool, "", quietLogger())
	checkBasePushForwardReadControl(t, w, records)

	if _, err := pool.Exec(ctx, `create function fail_first_base_settlement() returns trigger language plpgsql as $$
		begin
			if new.kind = 'forward_merge_read' and new.issue = 'CAPTURE-1' then
				raise exception 'fixture blocked the first forward read';
			end if;
			return new;
		end;
		$$;
		create trigger fail_first_base_settlement before insert on outbox
		for each row execute function fail_first_base_settlement()`); err != nil {
		t.Fatal(err)
	}
	if result, err := intake.ApplyFact(ctx, pool, "github", basePushEventID, basePushForwardReadFact(), w.handlers...); err != nil || result.Refusal != nil || result.Unspent {
		t.Fatalf("apply the base push: result %+v, error %v", result, err)
	}
	var fenced int
	if err := pool.QueryRow(ctx, `select count(*) from pull_requests where repo = $1 and number in ($2, $3) and base_moved = $4`,
		basePushRepo, basePushPR, laterPull, basePushNewBase).Scan(&fenced); err != nil || fenced != 2 {
		t.Fatalf("the push fenced %d rows, error %v, want 2", fenced, err)
	}
	drainBasePushOutbox(t, w)

	var retries int
	if err := pool.QueryRow(ctx, `select count(*) from outbox where kind = 'base_settlement' and attempts > 0
		and last_error like '%fixture blocked the first forward read%'`).Scan(&retries); err != nil || retries != 1 {
		t.Fatalf("the injected failure left %d settlement retries, error %v, want 1", retries, err)
	}
	const forwardKind = record.OutboxKindForwardMergeRead
	if got := outboxRowsOfKind(t, pool, basePushIssue, forwardKind); got != 0 {
		t.Fatalf("the failed issue queued %d forward reads, want none", got)
	}
	if got := outboxRowsOfKind(t, pool, laterIssue, forwardKind); got != 1 {
		t.Fatalf("the later issue queued %d forward reads after the first failed, want 1", got)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, basePushReadSQL, laterIssue, string(forwardKind)).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	var read record.ForwardMergeRead
	if err := json.Unmarshal(payload, &read); err != nil || read.Number != laterPull || read.Head != basePushPullHead {
		t.Fatalf("the later issue queued %+v, error %v, want pull request #%d at %s", read, err, laterPull, basePushPullHead)
	}
}

func TestABasePushQueuesAForwardReadWithoutAMergeabilityAnswer(t *testing.T) {
	t.Parallel()
	const key, repo, number = basePushIssue, basePushRepo, basePushPR
	const pullHead, baseHead = basePushPullHead, basePushNewBase
	const kind = record.OutboxKindForwardMergeRead
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedBasePushForwardRead(t, pool, records)
	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, batchAnswer(t, asked)
	})
	checkBasePushForwardReadControl(t, rig.w, records)

	if result, err := intake.ApplyFact(ctx, pool, "github", basePushEventID, basePushForwardReadFact(), rig.w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the base push: result %+v, error %v", result, err)
	}
	drainBaseRecheckRows(t, rig.w)
	forwardReadWait := testwait.Bounded(t, 10*time.Second, time.Second)
	testwait.WithinPolling(t, forwardReadWait, testwait.Poll, "GitHub's unanswered one-shot read to finish", func() bool {
		return rig.queries.Load() != 0 && rig.ended()
	})
	if asked := rig.askedOf(); !reflect.DeepEqual(asked, [][]int{{number}}) || rig.rest.Load() != 0 {
		t.Fatalf("GitHub was asked for %v with %d REST reads, want one GraphQL read of #%d", asked, rig.rest.Load(), number)
	}
	pr, err := store.ReadOnly(ctx, pool, "read the waiting task's pull request", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
		return records.PullRequestByNumber(ctx, tx, repo, number)
	})
	if err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.BaseMoved != baseHead || pr.HeadSHA != pullHead || !pr.StateReadAt.IsZero() ||
		pr.MergeState != record.MergeStateClean {
		t.Fatalf("after the unanswered read the pull request is %+v, want its base moved to %s and no mergeability answer", pr, baseHead)
	}
	drainBasePushOutbox(t, rig.w)

	var payload []byte
	testwait.WithinPolling(t, forwardReadWait, testwait.Poll, "the base push to queue a forward read without a mergeability answer", func() bool {
		err := pool.QueryRow(ctx, basePushReadSQL, key, string(kind)).Scan(&payload)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the forward-merge outbox: %v", err)
		}
		return err == nil
	})
	checkBasePushForwardRead(t, "after the base push", payload)
}

const (
	basePushRestartDSN   = "LEGION_TEST_BASE_PUSH_RESTART_DSN"
	basePushRestartStage = "LEGION_TEST_BASE_PUSH_RESTART_STAGE"
	basePushApplied      = "base push applied"
	basePushSettled      = "base push settled"
)

func TestABasePushQueuesAForwardReadAfterRestartWithoutAMergeabilityAnswer(t *testing.T) {
	if dsn := os.Getenv(basePushRestartDSN); dsn != "" {
		runBasePushRestartProcess(t, dsn)
		return
	}
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	seedBasePushForwardRead(t, pool, records)
	checkBasePushForwardReadControl(t, readRuntime(pool, "", quietLogger()), records)

	killBasePushProcess(t, basePushProcess(t, ctx, pool, "apply"), basePushApplied, func() {
		var receipt bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from processed_events where source = 'github' and event_id = $1)`,
			basePushEventID).Scan(&receipt); err != nil || !receipt {
			t.Fatalf("before killing the process: base push receipt = %t, error %v", receipt, err)
		}
		pr, err := store.ReadOnly(ctx, pool, "read the committed base push fence", func(ctx context.Context, tx pgx.Tx) (*record.PullRequest, error) {
			return records.PullRequestByNumber(ctx, tx, basePushRepo, basePushPR)
		})
		if err != nil || pr == nil || pr.BaseMoved != basePushNewBase || pr.MergeReadFence.IsZero() ||
			pr.HeadSHA != basePushPullHead || !pr.StateReadAt.IsZero() {
			t.Fatalf("before killing the process: pull request = %+v, error %v, want the committed base push fence and no mergeability answer", pr, err)
		}
		if got := outboxRowsOfKind(t, pool, basePushIssue, record.OutboxKindForwardMergeRead); got != 0 {
			t.Fatalf("before killing the process: outbox holds %d forward reads, want none", got)
		}
	})

	if output, err := basePushProcess(t, ctx, pool, "drain").CombinedOutput(); err != nil {
		t.Fatalf("restart and drain the outbox: %v\n%s", err, output)
	}
	const kind = record.OutboxKindForwardMergeRead
	if got := outboxRowsOfKind(t, pool, basePushIssue, kind); got != 1 {
		t.Fatalf("after restart and outbox drain: got %d forward_merge_read rows, want 1", got)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, basePushReadSQL, basePushIssue, string(kind)).Scan(&payload); err != nil {
		t.Fatalf("read the forward-merge outbox after restart: %v", err)
	}
	checkBasePushForwardRead(t, "after restart and outbox drain", payload)
}

func TestABaseSettlementCannotBeRetakenAfterTheProcessDiesAfterCommit(t *testing.T) {
	if dsn := os.Getenv(basePushRestartDSN); dsn != "" {
		runBasePushRestartProcess(t, dsn)
		return
	}
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	w := seedQueuedBaseSettlement(t, pool)

	killBasePushProcess(t, basePushProcess(t, ctx, pool, "settle"), basePushSettled, func() {
		if got := outboxRowsOfKind(t, pool, basePushIssue, record.OutboxKindForwardMergeRead); got != 1 {
			t.Fatalf("before killing the process: got %d committed forward reads, want 1", got)
		}
	})
	runner := w.newOutbox(nil, nil, nil, nil, false)
	rows, err := runner.listDue(ctx, basePushIssue, []record.OutboxKind{record.OutboxKindBaseSettlement}, time.Now().UTC().Add(2*outboxLease))
	if err != nil || len(rows) != 0 {
		t.Fatalf("after the worker died and its lease elapsed: %d settlement rows can be retaken, error %v, want none", len(rows), err)
	}
}

func TestABaseSettlementRollsBackItsForwardReadWhenItsLeaseIsLost(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	pool := isolatedOutboxPool(t)
	w := seedQueuedBaseSettlement(t, pool)
	runner := w.newOutbox(nil, nil, nil, nil, false)
	runner.engine = w.engine
	now := time.Now().UTC()
	rows, err := runner.listDue(ctx, basePushIssue, []record.OutboxKind{record.OutboxKindBaseSettlement}, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("before claiming: got %d due settlement rows, error %v, want 1", len(rows), err)
	}
	var old record.OutboxRow
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		var claimed bool
		old, claimed, err = runner.records.ClaimRow(ctx, tx, rows[0].ID, now, outboxLease)
		if err != nil || !claimed {
			return fmt.Errorf("claim the first lease: claimed %t, error %v", claimed, err)
		}
		newer, claimed, err := runner.records.ClaimRow(ctx, tx, old.ID, now.Add(2*outboxLease), outboxLease)
		if err != nil || !claimed || newer.LeaseToken == old.LeaseToken {
			return fmt.Errorf("replace the expired lease: claimed %t, error %v", claimed, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.execute(ctx, old); !errors.Is(err, record.ErrOutboxLeaseLost) {
		t.Errorf("execute with the replaced lease = %v, want %v", err, record.ErrOutboxLeaseLost)
	}
	if got := outboxRowsOfKind(t, pool, basePushIssue, record.OutboxKindForwardMergeRead); got != 0 {
		t.Fatalf("the worker with a replaced lease queued %d forward reads, want none", got)
	}
}

func seedQueuedBaseSettlement(t *testing.T, pool *store.Pool) *workflowRuntime {
	t.Helper()
	records := record.NewStore()
	seedBasePushForwardRead(t, pool, records)
	w := readRuntime(pool, "", quietLogger())
	checkBasePushForwardReadControl(t, w, records)
	if result, err := intake.ApplyFact(t.Context(), pool, "github", basePushEventID, basePushForwardReadFact(), w.handlers...); err != nil || result.Refusal != nil || result.Unspent {
		t.Fatalf("apply the base push: result %+v, error %v", result, err)
	}
	if got := outboxRowsOfKind(t, pool, basePushIssue, record.OutboxKindBaseSettlement); got != 1 {
		t.Fatalf("the base push queued %d settlement rows before the worker ran, want 1", got)
	}
	return w
}

func basePushProcess(t *testing.T, ctx context.Context, pool *store.Pool, stage string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, self, "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), basePushRestartDSN+"="+pool.Config().ConnString(), basePushRestartStage+"="+stage)
	return cmd
}

func killBasePushProcess(t *testing.T, cmd *exec.Cmd, reached string, verify func()) {
	t.Helper()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the base push process: %v", err)
	}
	waited := false
	defer func() {
		if !waited {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != reached+"\n" {
		t.Fatalf("the base push process did not reach %q: got %q, error %v", reached, line, err)
	}
	verify()
	if err := cmd.Process.Kill(); err != nil {
		t.Fatalf("kill the base push process: %v", err)
	}
	err = cmd.Wait()
	waited = true
	if err == nil || cmd.ProcessState.ExitCode() != -1 {
		t.Fatalf("the base push process did not die by signal: %v", err)
	}
}

func holdBasePushProcess(t *testing.T, reached string) {
	t.Helper()
	fmt.Fprintln(os.Stdout, reached)
	_, err := io.Copy(io.Discard, os.Stdin)
	t.Fatalf("the base push process was released before it was killed: %v", err)
}

func runBasePushRestartProcess(t *testing.T, dsn string) {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the base push test database: %v", err)
	}
	defer st.Close()
	w := readRuntime(st.Pool(), "", quietLogger())
	switch stage := os.Getenv(basePushRestartStage); stage {
	case "apply":
		result, err := intake.ApplyFact(ctx, w.pool, "github", basePushEventID, basePushForwardReadFact(), w.handlers...)
		if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
			t.Fatalf("apply the base push: result %+v, error %v", result, err)
		}
		holdBasePushProcess(t, basePushApplied)
	case "drain":
		result, err := intake.ApplyFact(ctx, w.pool, "github", basePushEventID, basePushForwardReadFact(), w.handlers...)
		if err != nil || result.Refusal != nil || !result.Duplicate || result.Unspent {
			t.Fatalf("redeliver the base push after restart: result %+v, error %v, want duplicate", result, err)
		}
		drainBasePushOutbox(t, w)
	case "settle":
		runner := w.newOutbox(nil, nil, nil, nil, false)
		runner.engine = w.engine
		runner.failFinish = func(record.OutboxRow) error {
			holdBasePushProcess(t, basePushSettled)
			return nil
		}
		rows, err := runner.listDue(ctx, basePushIssue, []record.OutboxKind{record.OutboxKindBaseSettlement}, time.Now().UTC())
		if err != nil || len(rows) != 1 {
			t.Fatalf("before settlement: got %d due rows, error %v, want 1", len(rows), err)
		}
		if err := runner.runRow(ctx, rows[0]); err != nil {
			t.Fatalf("run the base settlement: %v", err)
		}
		holdBasePushProcess(t, basePushSettled)
	default:
		t.Fatalf("unknown base push restart stage %q", stage)
	}
}
