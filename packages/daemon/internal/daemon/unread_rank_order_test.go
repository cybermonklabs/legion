package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testrank"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noCaptureOrder = "RANK_BOUND: The order was not committed within its bound."

var (
	captureStored = []string{"CAPTURE-4", "CAPTURE-3", "CAPTURE-2", "CAPTURE-1"}
	captureRanks  = []string{"CAPTURE-2", "CAPTURE-1", "CAPTURE-4", "CAPTURE-3"}
	captureNext   = []string{"CAPTURE-3", "CAPTURE-4", "CAPTURE-1", "CAPTURE-2"}
)

func captureRanksWithoutOrder() issues.ProjectWork {
	known := make([]testrank.Issue, 0, len(captureRoots))
	for _, root := range captureRoots {
		known = append(known, testrank.Issue{Key: root.key, Rank: root.rank, Seq: 2})
	}
	work := fixtureRanks("CAPTURE", known)
	work.Revision = 7
	work.Unread = &issues.RankUnread{Code: "RANK_BOUND", Reason: "The order was not committed within its bound."}
	return work
}

func captureOrder(revision int64, keys []string) issues.ProjectWork {
	return issues.ProjectWork{Project: "CAPTURE", Revision: revision, Keys: keys}
}

func storeCaptureOrder(t *testing.T, w *workflowRuntime, revision int64, keys []string) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.PutRankState(ctx, tx, "CAPTURE", record.RankState{Decision: &record.RankDecision{
			Project: "CAPTURE", Setting: record.BoardRankAlone, Committed: &record.CommittedOrder{Revision: revision, Keys: keys},
		}})
	}); err != nil {
		t.Fatalf("store the committed order: %v", err)
	}
}

func captureState(t *testing.T, w *workflowRuntime) record.RankState {
	t.Helper()
	state, err := store.ReadOnly(t.Context(), w.pool, "read the rank state", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return w.records.RankState(ctx, tx, "CAPTURE")
	})
	if err != nil {
		t.Fatalf("read the rank state: %v", err)
	}
	return state
}

func awaitCaptureRanks(t *testing.T, w *workflowRuntime) {
	t.Helper()
	testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the line to follow the ranks of the answer without an order", func() bool {
		state := captureState(t, w)
		return state.Unread == nil && state.Decision != nil && state.Decision.Committed == nil && state.Decision.NoOrder == noCaptureOrder &&
			followsOrder(startingLine(t, w), captureRanks)
	})
}

func TestTheBootGoesOnByTheRanksWhileDispatchCanReadNoOrder(t *testing.T) {
	t.Parallel()
	var work atomic.Pointer[issues.ProjectWork]
	answer := captureRanksWithoutOrder()
	work.Store(&answer)
	w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { writeFixtureWork(t, rw, r, *work.Load()) })
	storeCaptureOrder(t, w, 7, captureStored)

	if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
		t.Fatalf("the boot's reconcile while Dispatch can read no order: %v", err)
	}
	if state := captureState(t, w); state.Unread == nil || !strings.Contains(state.Unread.Reason, noCaptureOrder) {
		t.Fatalf("the rank state after the boot = %+v, want the stored order unread for %q", state, noCaptureOrder)
	}

	startFixtureRankReader(t, w)
	awaitCaptureRanks(t, w)

	next := captureOrder(8, captureNext)
	work.Store(&next)
	if err := w.readRankOrder(t.Context()); err != nil {
		t.Fatalf("read the next order: %v", err)
	}
	if state := captureState(t, w); state.Unread != nil || state.Decision == nil || state.Decision.Committed == nil || state.Decision.Committed.Revision != 8 {
		t.Fatalf("the rank state after the next order = %+v, want revision 8", state)
	}
	requireCaptureLine(t, w, "after the next order", captureNext)
}

func TestALineWithAnIssueWhoseRankIsUnreadKeepsItsPlaces(t *testing.T) {
	t.Parallel()
	const unread, reason = "CAPTURE-3", "the dependency closure exceeds the delivery rank issue limit"
	without := captureRanksWithoutOrder()
	without.Ranks.Order = slices.DeleteFunc(without.Ranks.Order, func(placed issues.PlacedIssue) bool { return placed.Issue == unread })
	without.Ranks.Unread = []issues.UnreadIssue{{Issue: unread, RankUnread: issues.RankUnread{Code: "RANK_BOUND", Reason: reason}}}
	requireKept := func(t *testing.T, w *workflowRuntime, when string, want []string) {
		t.Helper()
		testwait.WithinPolling(t, 30*time.Second, 20*time.Millisecond, "the daemon to say why it has no newer rank", func() bool {
			state := captureState(t, w)
			return state.Unread != nil && strings.Contains(state.Unread.Reason, reason)
		})
		requireCaptureLine(t, w, when, want)
		if line := startingLine(t, w); !slices.Contains(line, unread) {
			t.Fatalf("the starting part of the line %s = %v, want %s in it", when, line, unread)
		}
	}

	t.Run("after an order, the line has the places of a daemon without one", func(t *testing.T) {
		t.Parallel()
		w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { writeFixtureWork(t, rw, r, without) })
		storeCaptureOrder(t, w, 7, captureStored)
		if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
			t.Fatalf("the boot's reconcile: %v", err)
		}
		places := startingLine(t, w)
		startFixtureRankReader(t, w)
		requireKept(t, w, "after an order", places)
	})

	t.Run("after ranks, the line keeps them", func(t *testing.T) {
		t.Parallel()
		var work atomic.Pointer[issues.ProjectWork]
		whole := captureRanksWithoutOrder()
		work.Store(&whole)
		w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { writeFixtureWork(t, rw, r, *work.Load()) })
		if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
			t.Fatalf("the boot's reconcile: %v", err)
		}
		startFixtureRankReader(t, w)
		awaitCaptureRanks(t, w)

		work.Store(&without)
		if _, err := w.applyAdmissionFact(t.Context(), "delivery-rank", "a change of the project's ranks",
			intake.ProjectUpdated{Project: "CAPTURE", Seq: 2, AsksReread: true}); err != nil {
			t.Fatalf("apply the change of the project's ranks: %v", err)
		}
		requireKept(t, w, "after ranks", captureRanks)
	})
}

func TestARunningDaemonFollowsTheRanksWhileDispatchCanReadNoOrder(t *testing.T) {
	t.Parallel()
	var work atomic.Pointer[issues.ProjectWork]
	first := captureOrder(7, captureStored)
	work.Store(&first)
	w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { writeFixtureWork(t, rw, r, *work.Load()) })
	if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
		t.Fatalf("the boot's reconcile: %v", err)
	}
	requireCaptureLine(t, w, "after the boot", captureStored)
	startFixtureRankReader(t, w)
	applied := make(chan string, 2)
	queue, err := newTaskIssueQueue(w, w.dispatch.(dispatch.TaskIssueClient), func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
		applied <- snapshot.Issue
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	change := func(event int64, answer issues.ProjectWork) {
		t.Helper()
		work.Store(&answer)
		done := make(chan error, 1)
		if !queue.offer(t.Context(), intake.IssueHint{Issue: "CAPTURE-1", Kind: report.TaskDependencyChangedEvent, Event: event, Reload: true},
			func(err error) { done <- err }) {
			t.Fatalf("the queue refused change %d", event)
		}
		if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the change", "apply the workflow of CAPTURE-1", done); err != nil {
			t.Fatalf("change %d: %v", event, err)
		}
		if got := testwait.Receive(t, "the workflow of CAPTURE-1", applied); got != "CAPTURE-1" {
			t.Fatalf("change %d applied the workflow of %s", event, got)
		}
	}

	change(1, captureRanksWithoutOrder())
	awaitCaptureRanks(t, w)

	change(2, captureOrder(8, captureNext))
	if state := captureState(t, w); state.Unread != nil || state.Decision == nil || state.Decision.Committed == nil || state.Decision.Committed.Revision != 8 {
		t.Fatalf("the rank state after the next order = %+v, want revision 8", state)
	}
	requireCaptureLine(t, w, "after the next order", captureNext)
}

func TestTheBootStopsWhereItsReadOfTheOrderFails(t *testing.T) {
	t.Parallel()
	for name, serve := range map[string]func(*testing.T, http.ResponseWriter, *http.Request){
		"Dispatch is out": func(_ *testing.T, rw http.ResponseWriter, _ *http.Request) {
			http.Error(rw, "out", http.StatusServiceUnavailable)
		},
		"the order has no list of issues": func(t *testing.T, rw http.ResponseWriter, r *http.Request) {
			writeFixtureWork(t, rw, r, captureOrder(8, nil))
		},
		"the order has a revision below zero": func(t *testing.T, rw http.ResponseWriter, r *http.Request) {
			writeFixtureWork(t, rw, r, captureOrder(-1, captureNext))
		},
		"the order is of another project": func(t *testing.T, rw http.ResponseWriter, r *http.Request) {
			writeFixtureWork(t, rw, r, issues.ProjectWork{Project: "OTHER", Revision: 8, Keys: []string{"OTHER-1"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { serve(t, rw, r) })
			storeCaptureOrder(t, w, 7, captureStored)
			if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err == nil {
				t.Fatal("the boot went on, want the failed read of the order")
			}
			state := captureState(t, w)
			if state.Unread == nil || state.Unread.Reason != record.RankReasonBoot {
				t.Fatalf("the daemon says of its order %+v, want that it has read none since it started", state.Unread)
			}
			if state.Decision == nil || state.Decision.Committed == nil || state.Decision.Committed.Revision != 7 || !slices.Equal(state.Decision.Committed.Keys, captureStored) {
				t.Fatalf("the stored decision after the failed read = %+v, want the order of revision 7", state.Decision)
			}
		})
	}
}
