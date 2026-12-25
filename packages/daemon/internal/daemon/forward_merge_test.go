package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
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

func TestABasePushQueuesAForwardReadWithoutAMergeabilityAnswer(t *testing.T) {
	t.Parallel()
	const (
		key        = "CAPTURE-1"
		repo       = "acme/widgets"
		number     = 86
		task       = "input"
		joinedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		pullHead   = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		baseHead   = "cccccccccccccccccccccccccccccccccccccccc"
	)
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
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

	rig := newBatchRig(t, pool, func(_ int32, asked []int, _ http.Header) (int, string) {
		return http.StatusOK, batchAnswer(t, asked)
	})
	const readPayload = `select payload from outbox where issue = $1 and kind = $2`
	kind := record.OutboxKindForwardMergeRead
	checkRead := func(when string, payload []byte) {
		t.Helper()
		var got record.ForwardMergeRead
		if err := json.Unmarshal(payload, &got); err != nil {
			t.Fatalf("%s: decode the forward read: %v", when, err)
		}
		want := record.ForwardMergeRead{ID: got.ID, Generation: 1, Task: task, Repo: repo, Number: number,
			BaseBranch: "main", From: joinedHead, Head: pullHead, Carry: true}
		if got.ID == "" || got != want {
			t.Fatalf("%s: forward read = %+v, want %+v with a nonempty ID", when, got, want)
		}
	}

	rollback := errors.New("roll back the direct settlement control")
	events := workflowcore.NewEvents(rig.w.runner, workflowcore.New(records, rig.w.engine))
	if err := store.TransactScoped(ctx, pool, "check the forward read owed by the fixture", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if err := events.Settle(ctx, tx, key, "forward-read-control"); err != nil {
			return err
		}
		var payload []byte
		if err := tx.QueryRow(ctx, readPayload, key, string(kind)).Scan(&payload); err != nil {
			return fmt.Errorf("direct settlement of the fixture must queue a forward read: %w", err)
		}
		checkRead("direct settlement control", payload)
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatalf("check the direct settlement control: %v", err)
	}
	if got := outboxRowsOfKind(t, pool, key, kind); got != 0 {
		t.Fatalf("before the base push the outbox holds %d forward reads, want none", got)
	}

	push := intake.BasePush{Repo: repo, Branch: "main", After: baseHead}
	if result, err := intake.ApplyFact(ctx, pool, "github", "push-onto-main", push, rig.w.handlers...); err != nil || result.Refusal != nil {
		t.Fatalf("apply the base push: result %+v, error %v", result, err)
	}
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

	var payload []byte
	testwait.WithinPolling(t, forwardReadWait, testwait.Poll, "the base push to queue a forward read without a mergeability answer", func() bool {
		err := pool.QueryRow(ctx, readPayload, key, string(kind)).Scan(&payload)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the forward-merge outbox: %v", err)
		}
		return err == nil
	})
	checkRead("after the base push", payload)
}
