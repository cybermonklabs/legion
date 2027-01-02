package daemon

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestDeliveryRankReaderRetriesTheBootAsk(t *testing.T) {
	t.Parallel()
	w := rankReaderAtBoot(t)
	const project, key = "RANK", "RANK-1"
	first, second, release := make(chan time.Time, 1), make(chan time.Time, 1), make(chan struct{})
	calls := 0
	client := rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		calls++
		if calls <= 2 && (len(returned) != 0 || !slices.Equal(starting, []string{key}) || !slices.Equal(waiting, []string{key})) {
			t.Errorf("call %d asks for returned %v, starting %v and waiting %v, want only %s starting and waiting", calls, returned, starting, waiting, key)
		}
		switch calls {
		case 1:
			first <- time.Now()
			return dispatch.DeliveryRankAnswer{}, errors.New("test: Dispatch did not answer in time")
		case 2:
			second <- time.Now()
			select {
			case <-release:
			case <-ctx.Done():
				return dispatch.DeliveryRankAnswer{}, ctx.Err()
			}
		}
		return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, nil)}, nil
	}}
	w.dispatch = client
	startFixtureRankReader(t, w)
	began := testwait.Receive(t, "first rank request", first)
	again := testwait.Receive(t, "rank retry", second)
	if delay := again.Sub(began); delay < rankRetryBase/2 {
		t.Fatalf("wait before retry = %v, want at least %v", delay, rankRetryBase/2)
	}
	state, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, project)
	})
	if err != nil || state.Unread == nil || state.Unread.Reason != "Dispatch did not answer the read: test: Dispatch did not answer in time" {
		t.Fatalf("state while Dispatch holds retry = %+v, %v", state.Unread, err)
	}
	if got := slotHolders(t, w.pool); len(got) != 0 {
		t.Fatalf("the unread answer gave %s a slot: %v", key, got)
	}
	close(release)
	testwait.Eventually(t, "the accepted decision to give RANK-1 a slot", func() bool { return slices.Contains(slotHolders(t, w.pool), key) })
}

func TestDeliveryRankReaderAsksAgainWhenAHiddenAnswerExpires(t *testing.T) {
	t.Parallel()
	w := rankReaderAtBoot(t)
	clock := clocktest.New(time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC))
	w.rankClock = clock
	w.admission.UseClock(clock.Now)
	reads := make(chan struct{}, 8)
	w.dispatch = rankReaderDispatch{read: func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		decision := fixtureRank(project, returned, starting, holding, waiting, nil)
		decision.HiddenInputs = true
		reads <- struct{}{}
		return dispatch.DeliveryRankAnswer{Decision: decision}, nil
	}}
	startFixtureRankReader(t, w)
	testwait.Receive(t, "the first rank read", reads)
	clock.AwaitArmedAt(t, "the hidden answer's expiry", clock.Now().Add(record.HiddenRankTTL))
	if len(reads) != 0 {
		t.Fatal("the reader asked again before the answer expired")
	}
	clock.Advance(record.HiddenRankTTL)
	testwait.Receive(t, "the rank read after the expiry", reads)
}

func TestDeliveryRankStampsTheDecisionBeforeSendingTheRequest(t *testing.T) {
	t.Parallel()
	ask := intake.RankAsk{Project: "RANK", Starting: []string{"RANK-1"}, Holding: []string{"RANK-2"}, Waiting: []string{"RANK-1"}}
	dispatchRead := time.Now().Add(-time.Hour)
	var inRequest time.Time
	w := &workflowRuntime{dispatch: rankReaderDispatch{read: func(_ context.Context, _ string, _, _, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		inRequest = time.Now()
		if !slices.Equal(holding, ask.Holding) || !slices.Equal(waiting, ask.Waiting) {
			t.Errorf("holding = %v and waiting = %v, want %v and %v", holding, waiting, ask.Holding, ask.Waiting)
		}
		return dispatch.DeliveryRankAnswer{Decision: &issues.DeliveryRankDecision{
			Project: ask.Project, HiddenInputs: true, ReadAt: dispatchRead, First: new("RANK-1"),
			Holders: []issues.RankHolder{{Issue: "RANK-2", BelowFirst: true}},
		}}, nil
	}}}
	before := time.Now()
	got := w.fetchDeliveryRank(t.Context(), ask)
	d := got.Answer
	if d == nil {
		t.Fatalf("rank read = %+v, want a decision", got)
	}
	if d.First != "RANK-1" || !slices.Equal(d.Holders, []record.RankHolder{{Issue: "RANK-2", BelowFirst: true}}) {
		t.Errorf("first %q, stored holders = %+v, want RANK-2 below RANK-1", d.First, d.Holders)
	}
	if d.RequestedAt.Before(before) || d.RequestedAt.After(inRequest) {
		t.Fatalf("request stamp = %s, want a time between %s and %s", d.RequestedAt, before, inRequest)
	}
	if !d.ReadAt.Equal(dispatchRead) || d.Expired(inRequest) || !d.Deadline().Equal(d.RequestedAt.Add(record.HiddenRankTTL)) {
		t.Fatalf("rank read at %s expires at %s, want Dispatch's read time %s and deadline from the request", d.ReadAt, d.Deadline(), dispatchRead)
	}
}

func rankReaderAtBoot(t *testing.T) *workflowRuntime {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const project, key = "RANK", "RANK-1"
	log := quietLogger()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, log, workflowtest.Core)
	a := admit.New(records, engine, 1, project, log)
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: key, Tree: key, Project: project, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Title: key, Status: "todo", Phase: phase.Admitted, Generation: 1, HandedOver: true}); err != nil {
			return err
		}
		_, err := a.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &workflowRuntime{pool: pool, admission: a, handlers: []intake.Handler{engine, a}, dispatchProject: project, bootID: "test", log: log}
}

type rankReaderDispatch struct {
	dispatch.Client
	read func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error)
}

func (d rankReaderDispatch) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	return d.read(ctx, project, returned, starting, holding, waiting)
}
