package daemon

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type orderReader func(ctx context.Context, project string) (issues.ProjectWork, error)

type orderDispatch struct {
	dispatch.Client
	read orderReader
}

func (d orderDispatch) ProjectWork(ctx context.Context, project string) (issues.ProjectWork, error) {
	return d.read(ctx, project)
}

const rankLineProject = "RANK"

var rankLine = []struct {
	key      string
	priority record.Priority
	rank     string
}{
	{"RANK-1", record.P3, "a"},
	{"RANK-2", record.P1, "c"},
	{"RANK-3", record.P1, "b"},
}

var rankLineOrder = issues.ProjectWork{Project: rankLineProject, Revision: 1, Keys: []string{"RANK-2", "RANK-3", "RANK-1"}}

func rankLineAtBoot(t *testing.T, log *slog.Logger) *workflowRuntime {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: rankLineProject, Repositories: testRepositories}, log, workflowtest.Core)
	a := admit.New(records, engine, 1, rankLineProject, log)
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, root := range rankLine {
			if err := recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: root.key, Tree: root.key, Project: rankLineProject,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Title: root.key, Status: "todo",
				Phase: phase.Admitted, Generation: 1, HandedOver: true, Priority: root.priority, Rank: root.rank}); err != nil {
				return err
			}
		}
		_, err := a.Reconcile(ctx, tx, nil, intake.NoBarrier(), intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &workflowRuntime{pool: pool, admission: a, handlers: []intake.Handler{engine, a}, dispatchProject: rankLineProject,
		bootID: "test", log: log}
}

func rankLineState(t *testing.T, w *workflowRuntime) record.RankState {
	t.Helper()
	state, err := store.ReadOnly(t.Context(), w.pool, "read the rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return record.NewStore().RankState(ctx, tx, w.dispatchProject)
	})
	if err != nil {
		t.Fatalf("read the rank state: %v", err)
	}
	return state
}

func rankLineWaiting(t *testing.T, w *workflowRuntime) []string {
	t.Helper()
	waiting, err := store.ReadOnly(t.Context(), w.pool, "judge the line", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		records := record.NewStore()
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return nil, err
		}
		judged, err := blockers.JudgeAdmission(ctx, tx, records, rankLineProject, nil, slots, 1, time.Now())
		return judged.Block.Waiting, err
	})
	if err != nil {
		t.Fatalf("judge the line: %v", err)
	}
	return waiting
}

func TestTheReaderAsksAgainUntilDispatchGivesAnOrder(t *testing.T) {
	t.Parallel()
	w := rankLineAtBoot(t, quietLogger())
	clock := clocktest.New(time.Date(2026, 12, 1, 14, 0, 0, 0, time.UTC))
	w.rankClock, w.rankWake = clock, make(chan struct{}, 1)
	answers := []struct {
		work   issues.ProjectWork
		err    error
		unread string
	}{
		{err: errors.New("test: Dispatch did not answer"), unread: record.RankReasonBoot},
		{work: issues.ProjectWork{Project: rankLineProject, Revision: 1, Unread: &issues.RankUnread{Code: "RANK_BOUND", Reason: "A cycle."}},
			unread: "Dispatch can read no order of the project: RANK_BOUND: A cycle."},
		{work: rankLineOrder},
	}
	reads := make(chan int, len(answers)+1)
	asked := 0
	w.dispatch = orderDispatch{read: func(context.Context, string) (issues.ProjectWork, error) {
		answer := answers[min(asked, len(answers)-1)]
		asked++
		reads <- asked
		return answer.work, answer.err
	}}
	startOrderReader(t, w)
	if err := w.readRankOrder(t.Context(), 0); err == nil {
		t.Fatal("the failed read gave no error")
	}
	for i, answer := range answers[:len(answers)-1] {
		testwait.Receive(t, "a read of the order", reads)
		next := clock.AwaitArmed(t, "the wait before the next read", 1)[0]
		if wait, most := next.Sub(clock.Now()), rankRetryBase<<i; wait < most/2 || wait > most {
			t.Errorf("after %d reads without an order the next one comes in %s, want %s to %s", i+1, wait, most/2, most)
		}
		if state := rankLineState(t, w); state.Decision != nil || state.Unread == nil || state.Unread.Reason != answer.unread {
			t.Errorf("after %d reads without an order the daemon has %+v, unread %+v; want no order, for %q", i+1, state.Decision, state.Unread, answer.unread)
		}
		if got := slotHolders(t, w.pool); len(got) != 0 {
			t.Fatalf("%v started with no order", got)
		}
		clock.Set(next)
	}
	testwait.Eventually(t, "the first issue of the order to take the slot", func() bool {
		return slices.Equal(slotHolders(t, w.pool), rankLineOrder.Keys[:1])
	})
	testwait.Receive(t, "the read that gave the order", reads)
	clock.Advance(time.Hour)
	if armed := clock.Armed(); len(armed) != 0 || len(reads) != 0 {
		t.Errorf("with an order the reader has %d reads more and waits for %v, want neither", len(reads), armed)
	}
}

func TestTheReaderBringsAnOrderThatWasTooSlowForAPass(t *testing.T) {
	t.Parallel()
	w := rankLineAtBoot(t, quietLogger())
	w.rankWake = make(chan struct{}, 1)
	w.dispatch = orderDispatch{read: func(ctx context.Context, _ string) (issues.ProjectWork, error) {
		if _, limited := ctx.Deadline(); limited {
			<-ctx.Done()
			return issues.ProjectWork{}, ctx.Err()
		}
		return rankLineOrder, nil
	}}
	w.readOrderForPass(t.Context(), 20*time.Millisecond)
	if got := slotHolders(t, w.pool); len(got) != 0 {
		t.Fatalf("%v started with no order", got)
	}
	startOrderReader(t, w)
	testwait.Eventually(t, "the first issue of the order to take the slot", func() bool {
		return slices.Equal(slotHolders(t, w.pool), rankLineOrder.Keys[:1])
	})
}

func TestWhatADaemonWithoutAnOrderStartsByEachAnswer(t *testing.T) {
	t.Parallel()
	const noRoute = "Dispatch has no route for the order that the daemon reads, so the line takes the order before the reader release: " +
		"priority first, then the work that came back, then new starts by board rank."
	for _, tc := range []struct {
		name    string
		work    issues.ProjectWork
		err     error
		holders []string
		waiting []string
		unread  string
		says    string
	}{
		{name: "an order", work: rankLineOrder, holders: []string{"RANK-2"}, waiting: []string{"RANK-3", "RANK-1"},
			says: "It has not started. It is 1st of 2 issues that have not started, in Dispatch's delivery rank."},
		{name: "ranks", work: ranksWithoutOrder(rankLineProject, 1, rankLineOrder.Keys), holders: []string{"RANK-2"}, waiting: []string{"RANK-3", "RANK-1"},
			says: "It has not started. It is 1st of 2 issues that have not started, in Dispatch's delivery rank."},
		{name: "ranks without one issue", work: ranksWithoutOrder(rankLineProject, 1, []string{"RANK-3", "RANK-1"}, "RANK-2"),
			holders: []string{"RANK-3"}, waiting: []string{"RANK-1", "RANK-2"},
			says: "It has not started. It is 1st of 2 issues that have not started, in Dispatch's delivery rank."},
		{name: "no route", err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}, holders: []string{"RANK-3"}, waiting: []string{"RANK-2", "RANK-1"},
			unread: record.RankReasonNoRoute, says: noRoute},
		{name: "neither an order nor ranks", work: issues.ProjectWork{Project: rankLineProject, Revision: 1, Unread: &issues.RankUnread{Code: "RANK_BOUND", Reason: "A cycle."}},
			waiting: []string{"RANK-1", "RANK-2", "RANK-3"}, unread: "Dispatch can read no order of the project: RANK_BOUND: A cycle.",
			says: "The daemon starts no issue from the line until it reads the project's order in Dispatch."},
		{name: "no answer", err: errors.New("test: Dispatch did not answer"), waiting: []string{"RANK-1", "RANK-2", "RANK-3"}, unread: record.RankReasonBoot,
			says: "The daemon starts no issue from the line until it reads the project's order in Dispatch."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &syncBuffer{}
			w := rankLineAtBoot(t, slog.New(slog.NewJSONHandler(logs, nil)))
			w.dispatch = orderDispatch{read: func(context.Context, string) (issues.ProjectWork, error) { return tc.work, tc.err }}
			w.readOrderForPass(t.Context(), time.Hour)
			if got := slotHolders(t, w.pool); !slices.Equal(got, tc.holders) {
				t.Errorf("slot holders = %v, want %v", got, tc.holders)
			}
			if got := rankLineWaiting(t, w); !slices.Equal(got, tc.waiting) {
				t.Errorf("waiting line = %v, want %v", got, tc.waiting)
			}
			state := rankLineState(t, w)
			if unread := state.Unread; (unread != nil) != (tc.unread != "") || unread != nil && unread.Reason != tc.unread {
				t.Errorf("the daemon says of its order %+v, want %q", unread, tc.unread)
			}
			reason, err := store.ReadOnly(t.Context(), w.pool, "project the state", func(ctx context.Context, tx pgx.Tx) (string, error) {
				state, err := projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: rankLineProject, Cap: 1, Now: time.Now().UTC()})
				if err != nil || state.Issues[tc.waiting[0]].WaitingLine == nil {
					return "", err
				}
				return state.Issues[tc.waiting[0]].WaitingLine.Reason, nil
			})
			if err != nil || reason != tc.says {
				t.Errorf("the reason of %s = %q, %v; want %q", tc.waiting[0], reason, err, tc.says)
			}
			lines := loggedMessages(t, logs.String(), "admission: Dispatch has no route for the order of the project, so the line takes the order of before that route")
			if want := tc.unread == record.RankReasonNoRoute; (len(lines) == 1) != want || want && lines[0]["project"] != rankLineProject {
				t.Errorf("the lines on a Dispatch without the route are %v, want one that names %s: %t", lines, rankLineProject, want)
			}
		})
	}
}
