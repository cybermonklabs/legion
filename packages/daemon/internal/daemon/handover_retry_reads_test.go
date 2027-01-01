package daemon

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const handOverRetryRoot, handOverRetryChild = "LEGION-1301", "LEGION-1302"

const handOverRetryReads, handOverRetryWebhookChecks = 3, 1

type refusedOnce struct{ refused bool }

func (h *refusedOnce) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	if !h.refused {
		h.refused = true
		return intake.Result{}, errors.New("the database refused the hand-over's transaction")
	}
	return intake.Result{}, nil
}

func seedHandOverRetry(t *testing.T, w *workflowRuntime) {
	t.Helper()
	until := time.Now().Add(time.Hour)
	parent := handOverRetryRoot
	if err := store.Transact(context.Background(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, issue := range []record.Issue{
			{Key: handOverRetryRoot, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: handOverRetryRoot,
				Project: "LEGION", Title: handOverRetryRoot, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done",
				Rank: "A", HandedOver: true, LingerUntil: &until},
			{Key: handOverRetryChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: handOverRetryRoot,
				Project: "LEGION", Title: handOverRetryChild, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress",
				DispatchStatus: "todo", Rank: "B"},
		} {
			if _, err := seedIssueAt(ctx, tx, w.records, issue, issue.Phase); err != nil {
				return err
			}
		}
		return w.records.PutHandover(ctx, tx, record.Handover{Issue: handOverRetryChild, Tree: handOverRetryRoot, Generation: 1})
	}); err != nil {
		t.Fatalf("seed the hand-over: %v", err)
	}
}

func TestAHandOverRetryAfterADispatchFailureTakesTheAnswersItsFirstAttemptRead(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	w, repos, github := changingRig(t, installs, quickInstallReads)
	seedHandOverRetry(t, w)
	client := &outboxDispatch{t: t, issue: dispatch.Issue{Key: handOverRetryChild, Status: "in_progress", ResolvedRepo: strangerRepo}}
	runner := &outbox{pool: w.pool, records: w.records, dispatch: client, handlers: []intake.Handler{&refusedOnce{}}, log: quietLogger(),
		prepareHandover: w.prepareHandover, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	row := leasedOutboxRow(t, w.pool, w.records, mustOutboxRow(t, handOverRetryChild,
		record.HandOverStatusWrite("todo", "in_progress", handOverRetryRoot, 1), time.Now()))
	reads := func() int64 {
		return int64(installs.reads("implement "+strangerRepo)+installs.reads("review "+strangerRepo)) + github.reads.Load()
	}
	webhookChecks := func() int {
		return len(slices.DeleteFunc(repos.webhookChecks(), func(repo string) bool { return !strings.EqualFold(repo, strangerRepo) }))
	}

	if err := runner.execute(context.Background(), row); err == nil {
		t.Fatal("the first attempt applied, want the database's refusal after its reads")
	}
	if got := reads(); got != 3 {
		t.Fatalf("the first attempt made %d GitHub reads, want 3: each App's installation on %s and its name", got, strangerRepo)
	}
	if got := webhookChecks(); got != 1 {
		t.Fatalf("the first attempt asked Dispatch to check its webhook App on %s %d times, want 1", strangerRepo, got)
	}
	client.getErr = &dispatch.TransientError{Err: errors.New("Dispatch answered 502")}
	if err := runner.execute(context.Background(), row); err == nil {
		t.Fatal("the second attempt ran, want Dispatch's 502")
	}
	client.getErr = nil
	if err := runner.execute(context.Background(), row); err != nil {
		t.Fatalf("the third attempt: %v", err)
	}
	if got := reads(); got != handOverRetryReads {
		t.Fatalf("the hand-over made %d GitHub reads by its third attempt, want %d", got, handOverRetryReads)
	}
	if got := webhookChecks(); got != handOverRetryWebhookChecks {
		t.Fatalf("the hand-over asked Dispatch to check its webhook App on %s %d times by its third attempt, want %d: each check reads GitHub",
			strangerRepo, got, handOverRetryWebhookChecks)
	}
	if len(client.handOvers) != 2 {
		t.Fatalf("hand-over writes %v, want the first attempt's and the third's", client.handOvers)
	}
}
