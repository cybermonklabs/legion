package daemon

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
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

// rankLineProject is the project of the three roots rankLineAtBoot files, which wait for its one
// slot. Each order of them starts a different one first: key order and board rank alone start
// RANK-1, the order before the reader release (priority, then board rank) starts RANK-3, and
// rankLineDecision, the decision Dispatch serves in TestADeliveryRankDecisionOrdersTheLine,
// starts RANK-2.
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

// rankLineDecision is the order Dispatch decides for the line: RANK-2, RANK-3, then RANK-1.
var rankLineDecision = []string{"RANK-2", "RANK-3", "RANK-1"}

// rankLineAtBoot is a daemon's admission at its boot over the three roots of rankLine, with a cap
// of one, and no decision read yet: the boot asked for one, which startFixtureRankReader's reader
// takes from the client the test sets.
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
		_, err := a.Reconcile(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return &workflowRuntime{pool: pool, admission: a, handlers: []intake.Handler{engine, a}, dispatchProject: rankLineProject,
		bootID: "test", log: log}
}

// rankLineUnread waits until the stored rank state holds reason as its unread reason, and returns
// the slot holders then. The read's fact writes that state and runs the admission pass in one
// transaction, so the holders are those that pass left.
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

// rankLineWaiting is the project's waiting line, in its order, as the admission judgement reads it.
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

// A decision Dispatch serves orders the line, and the pass starts its first issue: RANK-2, which
// neither key order, board rank alone nor the order before the reader release starts first.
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
		holders := make([]dispatch.RankHolder, 0, len(holding))
		for _, key := range holding {
			holders = append(holders, dispatch.RankHolder{Issue: key})
		}
		return dispatch.DeliveryRankAnswer{Decision: &dispatch.RankDecision{
			Project: project, Setting: string(record.BoardRankAlone),
			Bands: []dispatch.RankBand{{Band: record.BandAll, Returned: []string{}, Starting: ordered}},
			First: first, Holders: holders,
			ReadSet: dispatch.RankReadSet{Issues: map[string]int64{}, Projects: map[string]int64{project: 1}},
			ReadAt:  time.Now(),
		}}, nil
	}}
	startFixtureRankReader(t, w)
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the decision's first issue to take the slot", func() bool {
		return slices.Equal(slotHolders(t, w.pool), []string{"RANK-2"})
	})
}

// A Dispatch with no delivery-rank route leaves first admissions waiting, even with room below
// the ceiling. The legacy ordering is a display, never a local permission to start a run.
func TestADispatchWithNoDeliveryRankRouteStartsNoNewRun(t *testing.T) {
	t.Parallel()
	logs := &syncBuffer{}
	w := rankLineAtBoot(t, slog.New(slog.NewJSONHandler(logs, nil)))
	w.dispatch = rankReaderDispatch{read: func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error) {
		return dispatch.DeliveryRankAnswer{}, dispatch.ErrNoDeliveryRankRoute
	}}
	startFixtureRankReader(t, w)
	holders := rankLineUnread(t, w, record.RankReasonNoRoute)
	if len(holders) != 0 {
		t.Fatalf("slot holders after the no-route read = %v, want no first admission without a shared decision", holders)
	}
	if got := rankLineWaiting(t, w); len(got) != len(rankLine) {
		t.Fatalf("waiting line = %v, want all three never-started roots retained", got)
	}
	// The state serves the unavailable first-admission decision in its structured fields: the
	// admission's rank is unread for the missing route, nothing is active, and each never-started
	// root keeps its place in the line holding no slot and in no decision's band.
	state, err := store.ReadOnly(t.Context(), w.pool, "project the state", func(ctx context.Context, tx pgx.Tx) (api.State, error) {
		return projection.Project(ctx, projection.Inputs{Tx: tx, Store: record.NewStore(), Project: rankLineProject, Cap: 1, Now: time.Now().UTC()})
	})
	if err != nil {
		t.Fatalf("project the state: %v", err)
	}
	if rank := state.Admission.Rank; rank == nil || rank.Unread == nil || rank.Unread.Reason != record.RankReasonNoRoute {
		t.Fatalf("admission.rank = %+v, want it unread for the missing delivery-rank route (%q)", rank, record.RankReasonNoRoute)
	}
	if len(state.Admission.Active) != 0 {
		t.Fatalf("admission.active = %v, want no new run started", state.Admission.Active)
	}
	for _, root := range rankLine {
		line := state.Issues[root.key].WaitingLine
		if line == nil || line.Length != len(rankLine) || line.HoldsSlot == nil || *line.HoldsSlot || line.Priority != nil {
			t.Fatalf("%s's waitingLine = %+v, want a place among the %d waiting roots, holding no slot and in no decision's band",
				root.key, line, len(rankLine))
		}
	}
	// Each missing-route read logs the `delivery rank fallback` marker with its project, at warning
	// level (fetchDeliveryRank).
	lines := loggedLines(t, logs.String(), "delivery rank fallback")
	if len(lines) == 0 {
		t.Fatalf("no delivery rank fallback line in the daemon's log:\n%s", logs.String())
	}
	for _, line := range lines {
		if line["project"] != rankLineProject || line["level"] != slog.LevelWarn.String() {
			t.Fatalf("fallback line %v names project %v at level %v, want %s at %s",
				line, line["project"], line["level"], rankLineProject, slog.LevelWarn)
		}
	}
}

// Other unread answers also record the failure and leave new runs waiting.
func TestADeliveryRankReadThatFailsOtherwiseStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer dispatch.DeliveryRankAnswer
		err    error
		reason string
	}{
		{name: "no answer", err: errors.New("test: Dispatch did not answer in time"),
			reason: "Dispatch did not answer the read: test: Dispatch did not answer in time"},
		{name: "unread answer", answer: dispatch.DeliveryRankAnswer{Unread: &dispatch.RankUnread{Code: "RANK_TEST_UNREAD", Reason: "the test's board hides an input"}},
			reason: "Dispatch could not read the decision: RANK_TEST_UNREAD: the test's board hides an input"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			logs := &syncBuffer{}
			w := rankLineAtBoot(t, slog.New(slog.NewJSONHandler(logs, nil)))
			w.dispatch = rankReaderDispatch{read: func(context.Context, string, []string, []string, []string, []string) (dispatch.DeliveryRankAnswer, error) {
				return tc.answer, tc.err
			}}
			startFixtureRankReader(t, w)
			if holders := rankLineUnread(t, w, tc.reason); len(holders) != 0 {
				t.Fatalf("slot holders after the unread read = %v, want none", holders)
			}
			if lines := loggedLines(t, logs.String(), "delivery rank fallback"); len(lines) != 0 {
				t.Fatalf("the daemon logged the no-route fallback for another failure: %v", lines)
			}
		})
	}
}
