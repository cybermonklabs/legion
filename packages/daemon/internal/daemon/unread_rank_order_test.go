package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noCaptureOrder = "RANK_BOUND: The order was not committed within its bound."

var (
	captureStored = []string{"CAPTURE-4", "CAPTURE-3", "CAPTURE-2", "CAPTURE-1"}
	captureRanks  = []string{"CAPTURE-2", "CAPTURE-1", "CAPTURE-4", "CAPTURE-3"}
	captureNext   = []string{"CAPTURE-3", "CAPTURE-4", "CAPTURE-1", "CAPTURE-2"}
)

func captureOrder(revision int64, keys []string) issues.ProjectWork {
	return issues.ProjectWork{Project: "CAPTURE", Revision: revision, Keys: keys}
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

func requireCaptureRanks(t *testing.T, w *workflowRuntime, when string, want []string) {
	t.Helper()
	state := captureState(t, w)
	if state.Unread != nil || state.Decision == nil || state.Decision.Ranks == nil || state.Decision.NoOrder != noCaptureOrder {
		t.Fatalf("the rank state %s = %+v with the decision %+v, want the ranks of the answer without an order", when, state, state.Decision)
	}
	requireCaptureLine(t, w, when, want)
}

func TestTheOrderOfABootWhileDispatchCanReadNone(t *testing.T) {
	t.Parallel()
	const unread = "CAPTURE-4"
	without := []string{"CAPTURE-2", "CAPTURE-1", "CAPTURE-3"}
	neither := ranksWithoutOrder("CAPTURE", 7, nil)
	neither.Ranks = nil
	for name, tc := range map[string]struct {
		stored []string
		work   issues.ProjectWork
		want   []string
	}{
		"every rank was read": {stored: captureStored, work: ranksWithoutOrder("CAPTURE", 7, captureRanks), want: captureRanks},
		"an issue whose rank is unread is first in the order in force": {stored: captureStored, work: ranksWithoutOrder("CAPTURE", 7, without, unread),
			want: []string{unread, "CAPTURE-2", "CAPTURE-1", "CAPTURE-3"}},
		"an issue whose rank is unread has no place, with no order in force": {work: ranksWithoutOrder("CAPTURE", 7, without, unread),
			want: []string{"CAPTURE-2", "CAPTURE-1", "CAPTURE-3", unread}},
		"no rank was read either": {stored: captureStored, work: neither, want: captureStored},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { writeFixtureWork(t, rw, r, tc.work) })
			if tc.stored != nil {
				storeOrder(t, w.pool, "CAPTURE", 7, tc.stored)
			}
			if err := w.reconcileTaskAdmissionAtBoot(context.Background()); err != nil {
				t.Fatalf("the boot's reconcile while Dispatch can read no order: %v", err)
			}
			if tc.work.Ranks != nil {
				requireCaptureRanks(t, w, "after the boot", tc.want)
				return
			}
			state := captureState(t, w)
			if state.Unread != nil || state.Decision == nil || state.Decision.NoNewer == nil || !strings.Contains(state.Decision.NoNewer.Reason, noCaptureOrder) {
				t.Fatalf("the rank state after the boot = %+v with the decision %+v, want the stored order in force and %q for why there is no newer one",
					state, state.Decision, noCaptureOrder)
			}
			requireCaptureLine(t, w, "after the boot", tc.want)
		})
	}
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

	change(1, ranksWithoutOrder("CAPTURE", 7, captureRanks))
	requireCaptureRanks(t, w, "after the ranks", captureRanks)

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
		"the order is of another project": func(t *testing.T, rw http.ResponseWriter, r *http.Request) {
			writeFixtureWork(t, rw, r, issues.ProjectWork{Project: "OTHER", Revision: 8, Keys: []string{"OTHER-1"}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := captureRuntime(t, func(rw http.ResponseWriter, r *http.Request) { serve(t, rw, r) })
			storeOrder(t, w.pool, "CAPTURE", 7, captureStored)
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
