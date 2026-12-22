package daemon

import (
	"context"
	"encoding/json"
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
			}, record.PullRequestWritePut)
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
		// Replay after a lost row finish sees the observation already answered and skips Dispatch.
		if err := runner.execute(t.Context(), row); err != nil {
			t.Fatalf("replayed execute = %v", err)
		}
		if client.calls.Load() != 1 {
			t.Fatalf("Dispatch calls after replay = %d, want 1", client.calls.Load())
		}
	})

	// A Carry read (the read a pass of the task waits for) is retried until Dispatch decides it. A
	// Dispatch response with no base_merges_only field (one built before the field) and a
	// forward_merge_only of false decides nothing: recorded, it would read as a commit that is no
	// merge of main and send the task back. The control: an answer that holds base_merges_only,
	// false, is recorded. The cases fake the Dispatch response the daemon receives.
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
