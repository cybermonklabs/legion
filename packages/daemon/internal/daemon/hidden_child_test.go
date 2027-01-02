package daemon

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

type hidingListing struct {
	*childrenListing
	hidden atomic.Bool
}

func (d *hidingListing) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	if d.hidden.Load() && key == otherProjectChild {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "issue not found"}
	}
	return d.childrenListing.IssueRow(ctx, key)
}

func (d *hidingListing) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if d.hidden.Load() {
		return nil, nil
	}
	return d.childrenListing.ListChildren(ctx, parent)
}

func TestAChildThatDispatchHidesLeavesItsParentsWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		read func(*testing.T, *workflowRuntime)
	}{
		{"at the next controller tick", func(t *testing.T, w *workflowRuntime) {
			w.applyControllerTick(t.Context(), time.Now().Add(time.Second))
		}},
		{"at the owed pass after Dispatch asked for a reread", func(t *testing.T, w *workflowRuntime) {
			if err := store.TransactAdmission(t.Context(), w.pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := w.admission.Apply(ctx, tx, intake.ProjectUpdated{Project: "LEGION", Seq: 2, RankRevision: new(int64(2)), AsksReread: true})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			_, _, last := w.admission.OwedPasses()
			if _, err := w.applyOwedAdmissionPass(t.Context(), "the owed pass after the ask", intake.OwedPass{Since: last.Began}); err != nil {
				t.Fatal(err)
			}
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

			client.hidden.Store(true)
			tc.read(t, w)

			if row, held := foreignChildRow(t, pool); held {
				t.Errorf("the copy still holds %s as %+v", otherProjectChild, row)
			}
			if got := recordOf(t, pool, record.NewStore(), acceptingParent); got.Phase != phase.Testing || got.ChildrenWait != nil {
				t.Errorf("%s is in %s with the wait %+v, want testing, where a held accepting returns, and no wait", acceptingParent, got.Phase, got.ChildrenWait)
			}
		})
	}
}
