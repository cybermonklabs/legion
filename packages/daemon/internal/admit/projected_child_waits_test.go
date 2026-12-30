package admit

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/projection"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The state's admission.blocked names the waits on open children that live admission judges, by the same
// rule (Admission.SuppressImplicitChildWaits). Under the task workflow live admission judges no wait of an
// admitted parent on an open child, so the state names none and shows the parent active, not blocked; without
// the task workflow both name the wait.
func TestTheStateNamesTheChildWaitsLiveAdmissionJudges(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		taskWorkflow bool
		want         []string
	}{
		{name: "under the task workflow", taskWorkflow: true},
		{name: "without the task workflow", want: []string{cfFirst}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			admission := cfTree(t, pool, 3)
			seedMirrorChild(t, pool, cfFirst, "backlog", cfRoot)
			openGate(t, pool, admission, "gate-approved")
			if tc.taskWorkflow {
				admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
					return dispatch.WorkflowSnapshot{}, errors.New("this test reads no workflow")
				}, func(string) {})
			}
			var live []string
			for _, row := range blockedNow(t, pool, admission) {
				if row.Issue == cfRoot {
					live = row.BlockedBy
				}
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
			active := slices.Contains(state.Admission.Active, cfRoot)
			why := state.Issues[cfRoot].Why
			if !slices.Equal(live, tc.want) || !slices.Equal(shown, tc.want) {
				t.Fatalf("%s live admission holds %s on %v; the state's admission.blocked names it waiting on %v, admission.active holds it: %t, and its why is %+v; want both %v",
					tc.name, cfRoot, live, shown, active, why, tc.want)
			}
			if tc.taskWorkflow && (!active || why != nil && why.State == api.WhyBlocked) {
				t.Fatalf("%s the state's admission.active holds %s: %t, and its why is %+v; want it active and not blocked", tc.name, cfRoot, active, why)
			}
		})
	}
}
