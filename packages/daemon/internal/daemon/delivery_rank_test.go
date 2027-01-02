package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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

func TestDeliveryRankReaderSubscribesBeforeTakingAnAnswer(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "reread after subscribing"
		if fail {
			name = "unread after subscription failure"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := rankReaderAtBoot(t)
			const key, q = "RANK-1", "Q"
			firstAt := time.Now().UTC().Truncate(time.Microsecond)
			secondAt := firstAt.Add(time.Microsecond)
			var calls []string
			reads := 0
			second := make(chan []string, 1)
			release := make(chan struct{})
			w.setRankProjects = func(_ context.Context, projects []string) error {
				calls = append(calls, "subscribe "+strings.Join(projects, ","))
				if fail {
					return errors.New("test subscription refusal")
				}
				return nil
			}
			w.dispatch = rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
				calls = append(calls, "fetch")
				reads++
				decision := fixtureRank(project, returned, starting, holding, waiting, nil)
				decision.ReadSet.Projects[q] = 1
				decision.ReadAt = firstAt
				if reads <= 2 && (project != w.dispatchProject || len(returned) != 0 || !slices.Equal(starting, []string{key})) {
					t.Errorf("read %d asks for %s, returned %v and starting %v, want RANK and only %s starting", reads, project, returned, starting, key)
				}
				if reads == 2 {
					decision.ReadAt = secondAt
					second <- slices.Clone(calls)
					select {
					case <-release:
					case <-ctx.Done():
						return dispatch.DeliveryRankAnswer{}, ctx.Err()
					}
				}
				return dispatch.DeliveryRankAnswer{Decision: decision}, nil
			}}
			startFixtureRankReader(t, w)
			var got []string
			testwait.Eventually(t, "the second fetch without taking the first answer", func() bool {
				if id, _ := w.admission.RankDecision(); id != 0 {
					t.Fatal("the reader took the first answer before the second fetch")
				}
				select {
				case got = <-second:
					return true
				default:
					return false
				}
			})
			want, withTheRetry := []string{"fetch", "subscribe Q", "fetch"}, []string{"fetch", "subscribe Q", "subscribe ", "fetch"}
			if !slices.Equal(got, want) && !(fail && slices.Equal(got, withTheRetry)) {
				t.Fatalf("calls before second fetch = %q, want %q, or after a refusal %q, where the retry of the wanted projects is due by then", got, want, withTheRetry)
			}
			state, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
				return record.NewStore().RankState(ctx, tx, w.dispatchProject)
			})
			if err != nil || state.Decision != nil || state.Unread == nil {
				t.Fatalf("rank state while the second fetch is held = %+v, %v, want unread and no decision", state, err)
			}
			if got := slotHolders(t, w.pool); len(got) != 0 {
				t.Fatalf("first answer gave a slot: %v", got)
			}
			if fail {
				if want := "The Dispatch consumer cannot hear rank updates for [Q] yet."; state.Unread.Reason != want {
					t.Fatalf("unread reason = %q, want %q", state.Unread.Reason, want)
				}
				return
			}
			close(release)
			testwait.Eventually(t, "the second answer to be taken", func() bool {
				id, decision := w.admission.RankDecision()
				return id != 0 && decision.ReadAt.Equal(secondAt)
			})
		})
	}
}

const unanswered = "no answer"

func TestAFailedChangeOfTheRankProjectsIsTriedUntilOneSucceeds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		reads   []string
		fails   func(projects []string, failed int) bool
		askedBy time.Duration
		last    string
		alone   bool
		calls   []string
	}{
		{name: "the next decision needs the projects of before", reads: []string{"Q", "", "Q"}, last: "Q",
			fails: func(projects []string, _ int) bool { return len(projects) == 0 }},
		{name: "the next decision needs no more than before", reads: []string{"Q", "", ""}, last: "",
			fails: func(projects []string, _ int) bool { return len(projects) != 0 }},
		{name: "no further decision comes", reads: []string{"Q", ""}, last: "", alone: true,
			fails: func(projects []string, failed int) bool { return len(projects) == 0 && failed < 3 }},
		{name: "a read cannot be heard and no decision comes", reads: []string{"Q", unanswered}, last: "", alone: true,
			fails: func(projects []string, _ int) bool { return len(projects) != 0 }},
		{name: "a read that was due already hears more and gives no decision", reads: []string{"Q", "", "R", unanswered}, last: "", alone: true,
			fails: func(projects []string, failed int) bool { return len(projects) == 0 && failed == 0 }, askedBy: record.HiddenRankTTL,
			calls: []string{"Q", "", "Q,R", ""}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := rankReaderAtBoot(t)
			clock := clocktest.New(time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC))
			w.rankClock = clock
			w.admission.UseClock(clock.Now)
			var mu sync.Mutex
			var reads, failed int
			var decided uint64
			var calls []string
			var succeeded bool
			w.setRankProjects = func(_ context.Context, projects []string) error {
				mu.Lock()
				defer mu.Unlock()
				calls = append(calls, strings.Join(projects, ","))
				if row.fails(projects, failed) {
					succeeded = false
					if failed++; failed == 1 {
						decided, _ = w.admission.RankDecision()
					}
					clock.Advance(row.askedBy)
					return errors.New("test: NATS did not answer")
				}
				succeeded = succeeded || failed > 0 && calls[len(calls)-1] == row.last
				if _, decision := w.admission.RankDecision(); decision != nil {
					for _, project := range projects {
						if _, taken := decision.ReadSet.Projects[project]; taken {
							t.Errorf("a decision that needs %s was taken before a change that lets the reader hear it succeeded", project)
						}
					}
				}
				return nil
			}
			w.dispatch = rankReaderDispatch{read: func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
				mu.Lock()
				defer mu.Unlock()
				needs := row.reads[min(reads, len(row.reads)-1)]
				reads++
				if needs == unanswered {
					return dispatch.DeliveryRankAnswer{}, errors.New("test: Dispatch did not answer")
				}
				decision := fixtureRank(project, returned, starting, holding, waiting, nil)
				decision.HiddenInputs = reads < len(row.reads)
				if needs != "" {
					decision.ReadSet.Projects[needs] = 1
				}
				return dispatch.DeliveryRankAnswer{Decision: decision}, nil
			}}
			startFixtureRankReader(t, w)
			testwait.Until(t, fmt.Sprintf("a change of the rank projects to %q that succeeds after one that failed", row.last), func() (string, bool) {
				mu.Lock()
				defer mu.Unlock()
				if row.askedBy == 0 || failed == 0 || reads >= len(row.reads) {
					clock.Advance(rankRetryBase)
				}
				return fmt.Sprintf("%d reads, %d failed changes among those to %q", reads, failed, calls), reads >= len(row.reads) && succeeded
			})
			mu.Lock()
			defer mu.Unlock()
			if row.calls != nil && !slices.Equal(calls, row.calls) {
				t.Errorf("the changes of the rank projects were to %q, want %q", calls, row.calls)
			}
			if id, _ := w.admission.RankDecision(); row.alone && id != decided {
				t.Errorf("decision %d was taken after the first failed change, want the change tried again with decision %d alone", id, decided)
			}
		})
	}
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

// TestTheWorkflowReadsOfARankPassTakeNoTimeFromAHiddenAnswer answers a rank ask with a decision that has hidden
// inputs, as an older Dispatch does, so the decision expires record.HiddenRankTTL after its request. Dispatch's first
// workflow read takes that whole time on the rank clock and answers NO_ROUTE; later reads take none. Dispatch answers
// only the first rank read and holds any later one until the test ends, so the stored rank shows what the first pass
// did with its answer. The pass must read the workflows before it asks for the rank, so it takes the answer. A pass
// that reads them after the answer finds the answer expired and keeps the rank unread.
func TestTheWorkflowReadsOfARankPassTakeNoTimeFromAHiddenAnswer(t *testing.T) {
	t.Parallel()
	const project = "RANK"
	w := rankReaderAtBoot(t)
	clock := clocktest.New(time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC))
	w.rankClock = clock
	w.admission.UseClock(clock.Now)
	w.records, w.taskIssues = record.NewStore(), &taskIssueQueue{}
	var workflowReads, rankReads atomic.Int64
	w.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if workflowReads.Add(1) == 1 {
			clock.Advance(record.HiddenRankTTL)
		}
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for GET /api/v2/issues/" + key + "/workflow"}
	}, func(string) {})
	w.dispatch = rankReaderDispatch{read: func(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		if rankReads.Add(1) > 1 {
			<-ctx.Done()
			return dispatch.DeliveryRankAnswer{}, ctx.Err()
		}
		decision := fixtureRank(project, returned, starting, holding, waiting, nil)
		decision.HiddenInputs = true
		return dispatch.DeliveryRankAnswer{Decision: decision}, nil
	}}
	w.useRankWake()
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.readDeliveryRank(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the rank reader to return", done)
	}()
	outcome := testwait.Until(t, "the reader to apply the hidden answer", func() (string, bool) {
		if applied, _ := w.admission.RankDecision(); applied == 0 {
			return "", false
		}
		state, err := store.ReadOnly(t.Context(), w.pool, "read the rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
			return record.NewStore().RankState(ctx, tx, project)
		})
		if err != nil {
			t.Fatalf("read the rank state: %v", err)
		}
		switch {
		case state.Unread != nil:
			return "kept unread: " + state.Unread.Reason, true
		case state.Decision != nil:
			return "taken", true
		}
		return "", false
	})
	if reads := workflowReads.Load(); outcome != "taken" || reads == 0 {
		t.Fatalf("the hidden answer was %s after %d workflow reads, the first of %s, and %d rank reads; want it taken",
			outcome, reads, record.HiddenRankTTL, rankReads.Load())
	}
}

// TestASlowWorkflowReadHoldsTheRankRequestOnlyForItsBound answers no workflow read: each one waits until its context
// ends, as a read of a Dispatch that does not answer does. A rank pass reads the workflows before it asks for the rank,
// so the reads must end rankWorkflowReadBound after they start, on the rank clock, and the rank request must follow
// then. Without that bound the reads, and the rank request behind them, wait as long as the reader runs.
func TestASlowWorkflowReadHoldsTheRankRequestOnlyForItsBound(t *testing.T) {
	t.Parallel()
	w := rankReaderAtBoot(t)
	start := time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC)
	clock := clocktest.New(start)
	w.rankClock = clock
	w.admission.UseClock(clock.Now)
	w.records, w.taskIssues = record.NewStore(), &taskIssueQueue{}
	reading := make(chan string, 8)
	w.admission.UseTaskAdmission(func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		reading <- key
		<-ctx.Done()
		return dispatch.WorkflowSnapshot{}, ctx.Err()
	}, func(string) {})
	asked := make(chan time.Time, 8)
	w.dispatch = rankReaderDispatch{read: func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		asked <- clock.Now()
		return dispatch.DeliveryRankAnswer{Decision: fixtureRank(project, returned, starting, holding, waiting, nil)}, nil
	}}
	w.useRankWake()
	ctx, cancel := context.WithCancel(pg.Worker(t.Context(), pg.ClassSupervise))
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.readDeliveryRank(ctx)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the rank reader to return", done)
	}()
	key := testwait.Receive(t, "the rank pass's first workflow read", reading)
	// The pass arms the end of its reads before it starts the first one, so the end is armed once a read has begun.
	// A check now, not a wait, fails at once when no end is armed: a wait for it lasts as long as the test may run.
	bound := start.Add(rankWorkflowReadBound)
	if armed := clock.Armed(); !slices.ContainsFunc(armed, bound.Equal) {
		t.Fatalf("the workflow read of %s began with no end armed for %s on the rank clock; armed: %v", key, bound, armed)
	}
	if len(asked) != 0 {
		t.Fatalf("the rank request went out while the workflow read of %s had not ended", key)
	}
	clock.Advance(rankWorkflowReadBound)
	if at := testwait.Receive(t, "the rank request once the workflow reads end", asked); at.After(bound) {
		t.Fatalf("the rank request went out at %s, want by %s, when the workflow reads end", at, bound)
	}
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
