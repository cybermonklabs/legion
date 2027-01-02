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

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type hidingListing struct {
	*childrenListing
	hidden          atomic.Bool
	atList, atOrder func()
}

func (d *hidingListing) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if d.hidden.Load() && key == otherProjectChild {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "issue not found"}
	}
	return d.childrenListing.IssueRow(ctx, key)
}

func (d *hidingListing) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	once(&d.atList)
	children, err := d.childrenListing.ListChildren(ctx, parent)
	if d.hidden.Load() {
		children = slices.DeleteFunc(slices.Clone(children), func(child dispatch.IssueSummary) bool { return child.Key == otherProjectChild })
	}
	return children, err
}

func (d *hidingListing) RankOrder(context.Context, string) (dispatch.RankOrder, error) {
	once(&d.atOrder)
	return dispatch.RankOrder{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for the order"}
}

func once(hook *func()) {
	if run := *hook; run != nil {
		*hook = nil
		run()
	}
}

func hideAndAsk(t *testing.T, w *workflowRuntime, client *hidingListing) {
	t.Helper()
	client.hidden.Store(true)
	if err := store.TransactAdmission(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := w.admission.Apply(ctx, tx, intake.ProjectUpdated{Project: "LEGION", Seq: 2, RankRevision: new(int64(2)), AsksReread: true})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAChildThatDispatchHidesLeavesItsParentsWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		hide func(*testing.T, *workflowRuntime, *hidingListing)
	}{
		{"at the next controller tick", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			client.hidden.Store(true)
			w.applyControllerTick(t.Context(), time.Now().Add(time.Second))
		}},
		{"at the owed pass after Dispatch asked for a reread", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			hideAndAsk(t, w, client)
			applyOwed(t, w, "after the ask")
		}},
		{"where Dispatch asks while an owed pass reads", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			client.atOrder = func() { hideAndAsk(t, w, client) }
			applyOwed(t, w, "around the ask")
			if owed, paid, _ := w.admission.OwedPasses(); owed > paid {
				applyOwed(t, w, "after the ask")
			}
		}},
		{"where Dispatch asks while a controller tick reads", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			client.atList = func() {
				hideAndAsk(t, w, client)
				applyOwed(t, w, "before the tick writes")
			}
			w.applyControllerTick(t.Context(), time.Now().Add(time.Second))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			client := &hidingListing{childrenListing: &childrenListing{tickDispatch: &tickDispatch{}}}
			client.serveChild("in_progress", acceptingParent, 1)
			w := tickRuntimeIn(t, pool, client, "LEGION")
			seedAcceptingParent(t, pool)
			w.applyControllerTick(t.Context(), time.Now())
			if got := recordOf(t, pool, record.NewStore(), acceptingParent); got.ChildrenWait == nil || !strings.Contains(got.ChildrenWait.Reason, otherProjectChild) {
				t.Fatalf("before the switch %s holds %+v, want a wait that names %s", acceptingParent, got.ChildrenWait, otherProjectChild)
			}

			tc.hide(t, w, client)

			if client.atList != nil || client.atOrder != nil {
				t.Fatal("Dispatch never asked for a reread while the daemon read: the rest would prove nothing")
			}
			if row, held := foreignChildRow(t, pool); held {
				t.Errorf("the copy still holds %s as %+v", otherProjectChild, row)
			}
			if got := recordOf(t, pool, record.NewStore(), acceptingParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
				t.Errorf("%s is in %s with the wait %+v, want testing, where a held accepting returns, and no wait", acceptingParent, got.Phase, got.ChildrenWait)
			}
		})
	}
}

func TestAChildThatClosedBeforeDispatchHidItLeavesItsParentsReason(t *testing.T) {
	t.Parallel()
	const openChild = "OTHR-7"
	for _, tc := range []struct {
		name string
		hide func(*testing.T, *workflowRuntime, *hidingListing)
	}{
		{"at the next controller tick", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			client.hidden.Store(true)
			w.applyControllerTick(t.Context(), time.Now().Add(2*time.Second))
		}},
		{"at the owed pass after Dispatch asked for a reread", func(t *testing.T, w *workflowRuntime, client *hidingListing) {
			hideAndAsk(t, w, client)
			applyOwed(t, w, "after the ask")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			client := &hidingListing{childrenListing: &childrenListing{tickDispatch: &tickDispatch{}}}
			serve := func(status string, seq int64) {
				parent := acceptingParent
				client.serveChild(status, parent, seq)
				client.serve(dispatch.Issue{Key: openChild, Project: otherProject, Status: "in_progress", Parent: &parent, LastSeq: 1})
				client.children[parent] = append(client.children[parent], dispatch.IssueSummary{Key: openChild, Status: "in_progress", Parent: &parent, LastSeq: 1})
			}
			waiting := func(when string, children ...string) {
				t.Helper()
				got := recordOf(t, pool, record.NewStore(), acceptingParent)
				if got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || !slices.Equal(slices.Sorted(slices.Values(got.ChildrenWait.Children)), children) {
					t.Fatalf("%s %s is in %s with the wait %+v, want a wait on %v", when, acceptingParent, got.Phase, got.ChildrenWait, children)
				}
				for _, child := range []string{otherProjectChild, openChild} {
					if named := strings.Contains(got.ChildrenWait.Reason, child); named != slices.Contains(children, child) {
						t.Fatalf("%s the wait's reason is %q, want it to name %v alone", when, got.ChildrenWait.Reason, children)
					}
				}
			}
			serve("in_progress", 1)
			w := tickRuntimeIn(t, pool, client, "LEGION")
			seedAcceptingParent(t, pool)
			w.applyControllerTick(t.Context(), time.Now())
			serve("done", 2)
			w.applyControllerTick(t.Context(), time.Now().Add(time.Second))
			if row, _ := foreignChildRow(t, pool); row.Status != "done" {
				t.Fatalf("the copy holds %s as %+v, want done: the rest would prove nothing", otherProjectChild, row)
			}
			waiting("before the switch", otherProjectChild, openChild)

			tc.hide(t, w, client)

			waiting("after the switch", openChild)
		})
	}
}
