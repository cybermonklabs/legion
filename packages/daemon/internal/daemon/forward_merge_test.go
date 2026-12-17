package daemon

import (
	"context"
	"net/http"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	planwords "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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

func TestOutboxForwardMergeReadCompletesRemoteNotReadAndAppliesItsAnswerIdempotently(t *testing.T) {
	t.Parallel()
	const (
		baseSHA      = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		approvedHead = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		pushedHead   = "2222222222222222222222222222222222222222"
	)

	// seedPending stands the issue in merging on today's plan (seedIssueAt), so the read and its
	// pull request's row name the plan's one task, planwords.DefaultTask, and records #42 with pending as
	// its forward read and the read's outbox row leased.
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

	// An older Dispatch answers 404 for the route. Each read completes its outbox row without an
	// error, so no row retries in the outbox; the workflow records no answer and queues the read
	// again, a new read each time, so the approval it decides reads pending.
	t.Run("older Dispatch 404 completes each row and queues the read again", func(t *testing.T) {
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
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
		runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}}

		for read := 1; read <= 4; read++ {
			if err := runner.execute(t.Context(), row); err != nil {
				t.Fatalf("execute %d on older Dispatch 404 = %v, want nil so remote not-read does not retry the row", read, err)
			}
			if client.calls.Load() != int32(read) {
				t.Fatalf("after read %d Dispatch calls = %d, want one a read", read, client.calls.Load())
			}
			stored := readStored(t, pool, records)
			if stored == nil || stored.Answer != nil || stored.Attempt != read {
				t.Fatalf("stored read after read %d = %+v, want it queued again as attempt %d with no answer", read, stored, read)
			}
			row = leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", stored.ForwardMergeRead, time.Now().UTC()))
		}
	})

	t.Run("an answer that carries records once and replaying the same delivery is idempotent", func(t *testing.T) {
		t.Parallel()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		pending := record.ForwardMergeRead{
			ID: "obs-clean", Generation: 1, Task: planwords.DefaultTask, Repo: "acme/widgets", Number: 42,
			BaseBranch: "main", From: approvedHead, Head: pushedHead,
		}
		row := seedPending(t, pool, records, pending)
		carries := dispatch.ForwardMergeAnswer{
			Read: true, Base: baseSHA, From: approvedHead, To: pushedHead,
			BaseMergesOnly: true, ConflictMerges: []string{},
		}
		client := &forwardMergeDispatch{answer: carries}
		engine := workflow.New(records, workflow.Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
		runner := &outbox{pool: pool, records: records, log: quietLogger(), dispatch: client, handlers: []intake.Handler{engine}}

		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("first execute = %v", err)
		}
		want := record.ForwardRead{ForwardMergeRead: pending, Answer: &carries}
		if got := readStored(t, pool, records); got == nil || !reflect.DeepEqual(*got, want) {
			t.Fatalf("stored read = %+v, want %+v", got, want)
		}
		// Replay after a lost row finish sees the observation already answered and skips Dispatch.
		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("replayed execute = %v", err)
		}
		if client.calls.Load() != 1 {
			t.Fatalf("Dispatch calls after replay = %d, want 1", client.calls.Load())
		}
	})
}
