package workflow

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// TestAFreshlyAcceptedOrdinaryPlanAttests drives the gate of a newly accepted plan, one of each
// ordinary shape this release admits, and reads the bit its run is recorded with. A false bit on a
// fresh plan would select the legacy evidence format, which the merge decision does not read, so
// none may carry one.
//
// The second arm is the control, and it reads where the bit comes from rather than only that it is
// set: on a clone whose run_retros.task_attestations defaults to false the same gate leaves it
// false, because MarkRunStarted names the column only to write false for a run with no row
// (record/run_retro.go:97-105), and migration 20261206214137 set the column's default to true. A
// fresh plan attests by that default, not by any write, so every path that inserts a run row
// depends on it.
func TestAFreshlyAcceptedOrdinaryPlanAttests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		tasks []planTask
	}{
		{name: "an implementer reviewed by a task of its own", tasks: []planTask{
			{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
			{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer"}, needs: []string{"a"}, state: record.TaskWaiting}}},
		{name: "a sole reviewer whose key is the input's implementer's", tasks: []planTask{
			{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting},
			{id: "b", steps: []string{"reviewer"}, agents: []claim.Agent{"implementer"}, needs: []string{"a"}, state: record.TaskWaiting}}},
		{name: "a plan with no checker", tasks: []planTask{
			{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskWaiting}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, legacyDefault := range []bool{false, true} {
				pool := attestationPool(t)
				if legacyDefault {
					if _, err := pool.Exec(t.Context(), "alter table run_retros alter column task_attestations set default false"); err != nil {
						t.Fatalf("control: make new run rows default to false: %v", err)
					}
				}
				root := stepRoot(t, pool, phase.Admitted)
				seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
				seedTasks(t, pool, root.Key, root.Generation, tc.tasks...)
				firstStep(t, pool, returnEngine(), root.Key)
				var run *record.RunRetro
				seedRecord(t, pool, func(tx pgx.Tx) (err error) {
					run, err = record.NewStore().RunRetro(t.Context(), tx, root.Key, root.Generation)
					return err
				})
				t.Logf("%s (the column defaults to false %t): the run after the gate attests %t", tc.name, legacyDefault, run != nil && run.TaskAttestations)
				if run == nil {
					t.Fatalf("%s: the gate of the fresh plan wrote no run row, so this case reads nothing about its bit", tc.name)
				}
				switch {
				case !legacyDefault && !run.TaskAttestations:
					t.Errorf("%s: a fresh plan's run on the shipped schema reads task attestations false, so it would take the legacy evidence format and the merge decision would not read it", tc.name)
				case legacyDefault && run.TaskAttestations:
					t.Errorf("%s: control: the run reads true on a clone whose column defaults to false, so this test cannot tell a written bit from a defaulted one", tc.name)
				}
			}
		})
	}
}
