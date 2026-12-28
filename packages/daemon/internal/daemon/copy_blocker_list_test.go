package daemon

import (
	"context"
	"maps"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

const (
	copyBlocker    = "CAPTURE-20"
	copyPositional = "CAPTURE-30"
	copyNoRoute    = "CAPTURE-31"
)

func copyRig(t *testing.T, listing []dispatch.IssueSummary) *workflowRuntime {
	t.Helper()
	pool := isolatedOutboxPool(t)
	client := &bootClaimDispatch{outboxDispatch: &outboxDispatch{}, shown: map[string]dispatch.Issue{}, listing: listing}
	w := catchUpRigOn(t, pool, client, 1, quietLogger())
	w.consumers = bootClaimConsumers(t, pool)
	w.repositories = newRepositories("CAPTURE", ghrepo.Renames{})
	w.handlers = admit.Handlers(w.records, "CAPTURE", w.engine, w.admission)
	w.admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Open: true, Status: "backlog", Revision: 9}
		switch key {
		case copyPositional:
			snapshot.Plan = &dispatch.WorkflowPlan{ID: "plan-1", Generation: 1, Tasks: []dispatch.WorkflowTask{{ID: "design"}}}
		case copyNoRoute:
			return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route"}
		}
		return snapshot, nil
	}, func(string) {})
	return w
}

func checkCopiedBlockers(t *testing.T, w *workflowRuntime, want map[string][]string) {
	t.Helper()
	rows, err := store.ReadOnly(context.Background(), w.pool, "read the copy of Dispatch's issues",
		func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
			return w.records.DispatchIssuesOf(ctx, tx, slices.Sorted(maps.Keys(want)))
		})
	if err != nil {
		t.Fatal(err)
	}
	copied := make(map[string][]string, len(rows))
	for _, row := range rows {
		copied[row.Key] = row.Blockers
	}
	for key, blockers := range want {
		got, present := copied[key]
		if !present || !slices.Equal(got, blockers) {
			t.Errorf("the copy of %s holds blockers %q (row present: %t), want %q: a current-wire issue keeps Dispatch's eligibility, "+
				"not a copy of its blocker list (R68); an issue Dispatch shows on the older wire keeps its list", key, got, present, blockers)
		}
	}
}

func TestACopyWriteKeepsNoBlockerListOfACurrentWireIssue(t *testing.T) {
	t.Parallel()
	blocked := []string{copyBlocker}
	t.Run("the event handlers", func(t *testing.T) {
		t.Parallel()
		w := copyRig(t, nil)
		ctx := w.admission.ReadTaskAdmission(context.Background(), []string{copyPositional, copyNoRoute})
		apply := func(source, id string, fact intake.Fact) {
			t.Helper()
			if _, err := intake.ApplyFact(ctx, w.pool, source, id, fact, w.handlers...); err != nil {
				t.Fatalf("apply %s: %v", id, err)
			}
		}
		apply("dispatch", "issue-event", intake.DispatchIssue{Key: "CAPTURE-10", Seq: 4, Status: "backlog", Blockers: blocked})
		apply("api", "wave-release", intake.ChildAdoption{Tree: "CAPTURE-1",
			Children: []intake.AdoptedChild{{Issue: "CAPTURE-11", Parent: "CAPTURE-1", Status: "todo", BlockedBy: blocked, Seq: 5}}})
		apply("controller", "controller-tick", intake.ControllerTick{
			Observed: []intake.IssueStatus{{Key: "CAPTURE-12", Project: "CAPTURE", Status: "backlog", Blockers: blocked, Seq: 6}}})
		apply("dispatch", "positional-event", intake.DispatchIssue{Key: copyPositional, Seq: 7, Status: "backlog", Blockers: blocked})
		apply("dispatch", "no-route-event", intake.DispatchIssue{Key: copyNoRoute, Seq: 8, Status: "backlog", Blockers: blocked})
		checkCopiedBlockers(t, w, map[string][]string{
			"CAPTURE-10": nil, "CAPTURE-11": nil, "CAPTURE-12": nil, copyPositional: blocked, copyNoRoute: blocked,
		})
	})
	t.Run("the listing reconcile", func(t *testing.T) {
		t.Parallel()
		listing := []dispatch.IssueSummary{
			{Key: "CAPTURE-13", Title: "current", Status: "backlog", BlockedBy: blocked, LastSeq: 4},
			{Key: copyPositional, Title: "positional", Status: "backlog", BlockedBy: blocked, LastSeq: 5},
			{Key: copyNoRoute, Title: "no route", Status: "backlog", BlockedBy: blocked, LastSeq: 6},
		}
		w := copyRig(t, listing)
		keep := func(map[string]*record.Issue, dispatch.IssueSummary) bool { return true }
		if _, _, err := w.reconcileListing(context.Background(), listing, keep, false, nil); err != nil {
			t.Fatalf("reconcile the listing: %v", err)
		}
		checkCopiedBlockers(t, w, map[string][]string{"CAPTURE-13": nil, copyPositional: blocked, copyNoRoute: blocked})
	})
}
