package admit

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/projection"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The state's admission.blocked names the waits on open children that live admission judges, by the same
// rule (Admission.SuppressImplicitChildWaits). Under the task workflow live admission judges no wait of an
// admitted parent on an open child, so the state names none, and the parent's why is not blocked and names no
// wait on the child; without the task workflow both name the wait. On a Dispatch without the workflow route,
// live admission's read of the parent finds no route and it judges the wait; the state, whose request reads
// no Dispatch, names the wait too, also after a linger deadline's pass, which reads no Dispatch, judged on a
// daemon that publishes the state. On a plan whose tasks name no role (a plan by position), live admission
// judges the wait as on the older wire, and the state names it too. The pass that opens the parent's gate runs
// before the task workflow is on, so the parent has given its slot back by the time the state is read.
func TestTheStateNamesTheChildWaitsLiveAdmissionJudges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		taskWorkflow bool
		noRoute      bool
		positional   bool
		want         []string
	}{
		{name: "under the task workflow", taskWorkflow: true},
		{name: "without the task workflow", want: []string{cfFirst}},
		{name: "on a Dispatch without the workflow route", noRoute: true, want: []string{cfFirst}},
		{name: "on a plan whose tasks name no role", positional: true, want: []string{cfFirst}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := cfTree(t, pool, 3)
			seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
			openGate(t, pool, admission, "gate-approved")
			judged := context.Background()
			if tc.taskWorkflow {
				admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
					return dispatch.WorkflowSnapshot{}, errors.New("this test reads no workflow")
				}, func(string) {})
			}
			if tc.noRoute {
				admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
					return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}
				}, func(string) {})
				judged = admission.ReadTaskAdmission(judged, []string{cfRoot})
			}
			if tc.positional {
				admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
					return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 9, Status: "in_progress", Open: true, Labeled: true,
						Plan:      &dispatch.WorkflowPlan{ID: "positional", Source: "owner", Tasks: []dispatch.WorkflowTask{{ID: "work"}}},
						Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
				}, func(string) {})
				judged = admission.ReadTaskAdmission(judged, []string{cfRoot})
			}
			var live []string
			for _, row := range blockedUnder(t, judged, pool, admission) {
				if row.Issue == cfRoot {
					live = row.BlockedBy
				}
			}
			if tc.noRoute {
				admission.store = publishingStore()
				applyLingerDeadline(t, pool, admission, "linger-deadline")
			}
			var state api.State
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				if state, err = projection.Project(t.Context(), projection.Inputs{Tx: tx, Store: record.NewStore(), Project: testProject,
					Steps: admission.engine.GatedSteps(), Now: fixedNow, ChildWaits: admission.SuppressImplicitChildWaits}); err != nil {
					t.Fatalf("project the state: %v", err)
				}
			})
			shown, _ := pnBlocked(state, cfRoot)
			why := state.Issues[cfRoot].Why
			if !slices.Equal(live, tc.want) || !slices.Equal(shown, tc.want) {
				t.Fatalf("%s live admission holds %s on %v; the state's admission.blocked names it waiting on %v, and its why is %+v; want both %v",
					tc.name, cfRoot, live, shown, why, tc.want)
			}
			if tc.taskWorkflow && why != nil && (why.State == api.WhyBlocked || strings.Contains(why.Reason, cfFirst)) {
				t.Fatalf("%s the state's why of %s is %+v; want it not blocked and naming no wait on %s", tc.name, cfRoot, why, cfFirst)
			}
		})
	}
}

func blockedUnder(t *testing.T, ctx context.Context, pool *pgxpool.Pool, admission *Admission) []record.BlockedIssue {
	t.Helper()
	var blocked []record.BlockedIssue
	inTx(t, pool, func(tx pgx.Tx) {
		read, err := admission.tickRead(ctx, tx, func() (*passJudgement, error) {
			return (&operation{Admission: admission}).finalJudgement(ctx, tx)
		})
		if err != nil {
			t.Fatalf("read what is blocked: %v", err)
		}
		blocked = read.blocked
	})
	return blocked
}
