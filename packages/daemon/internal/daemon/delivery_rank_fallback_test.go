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

var rankLineDecision = []string{"RANK-2", "RANK-3", "RANK-1"}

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

func rankLineUnread(t *testing.T, w *workflowRuntime, reason string) []string {
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the unread reason "+reason, func() bool {
		state, err := store.ReadOnly(t.Context(), w.pool, "read rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
			return record.NewStore().RankState(ctx, tx, rankLineProject)
		})
		if err != nil {
			t.Fatalf("read the rank state: %v", err)
		}
		return state.Unread != nil && state.Unread.Reason == reason
	})
	return slotHolders(t, w.pool)
}

func TestADeliveryRankDecisionOrdersTheLine(t *testing.T) {
	t.Parallel()
	w := rankLineAtBoot(t, quietLogger())
	w.dispatch = rankReaderDispatch{read: func(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
		ordered := slices.DeleteFunc(slices.Clone(rankLineDecision), func(key string) bool { return !slices.Contains(starting, key) })
		if len(returned) != 0 || len(ordered) != len(starting) {
			t.Errorf("ask returned %v and starting %v, want only keys of %v starting", returned, starting, rankLineDecision)
		}
		var first string
		for _, key := range ordered {
			if first == "" && slices.Contains(waiting, key) {
				first = key
			}
		}
		holders := make([]issues.RankHolder, 0, len(holding))
		for _, key := range holding {
			holders = append(holders, issues.RankHolder{Issue: key})
		}
		return dispatch.DeliveryRankAnswer{Decision: &issues.DeliveryRankDecision{
			Project: project, Setting: string(record.BoardRankAlone),
			Bands: []issues.RankBand{{Band: record.BandAll, Returned: []string{}, Starting: ordered}},
			First: &first, Holders: holders,
			ReadSet: issues.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{project: 1}},
			ReadAt:  time.Now(),
		}}, nil
	}}
	startFixtureRankReader(t, w)
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the decision's first issue to take the slot", func() bool {
		return slices.Equal(slotHolders(t, w.pool), []string{"RANK-2"})
	})
}

func TestADeliveryRankReadThatFailsStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer dispatch.DeliveryRankAnswer
		err    error
		reason string
	}{
		{name: "no answer", err: errors.New("test: Dispatch did not answer in time"),
			reason: "Dispatch did not answer the read: test: Dispatch did not answer in time"},
		{name: "a Dispatch that lacks the route", err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for GET /api/internal/projects/RANK/work"},
			reason: "Dispatch did not answer the read: NO_ROUTE"},
		{name: "unread answer", answer: dispatch.DeliveryRankAnswer{Unread: &issues.RankUnread{Code: "RANK_TEST_UNREAD", Reason: "the test's board hides an input"}},
			reason: "Dispatch could not read the decision: RANK_TEST_UNREAD: the test's board hides an input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := rankLineAtBoot(t, quietLogger())
			w.dispatch = rankReaderDispatch{read: func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error) {
				return tc.answer, tc.err
			}}
			startFixtureRankReader(t, w)
			if holders := rankLineUnread(t, w, tc.reason); len(holders) != 0 {
				t.Fatalf("slot holders after the unread read = %v, want none", holders)
			}
		})
	}
}
