package daemon

import (
	"slices"
	"testing"
)

// The project's first flow boot (flow_boots) marks where the flow record begins: the flow readings
// count the legacy repositories from it, and its first insert seeds the deliveries and the issues
// that stood before it. The legacy boot fact wrote it (record.Store.InitFlowBoot), and no production
// code applies that fact since the task workflow, so a store that first boots with the flow record
// after the change kept no row. The boot's record writes it, once: a later boot keeps the first time.
func TestTheBootRecordsTheProjectsFirstFlowBootOnce(t *testing.T) {
	t.Parallel()
	r := newResetBootRig(t)
	pool := r.st.Pool()
	if got := textRows(t, pool, `select project from flow_boots`); len(got) != 0 {
		t.Fatalf("the store holds the flow boots %q before the boot, want none", got)
	}
	const firstBoot = `select concat_ws(' ', f.project, (f.first_boot_at = b.started_at)::text) from flow_boots f
		join daemon_boot b on b.project = f.project and b.id = (select min(id) from daemon_boot d
			where d.project = f.project and exists (select 1 from design_gate_verdict_boots m where m.boot = d.id))`
	for _, run := range []string{stateTestRun, nextBootRun} {
		if err := r.boot(run, r.records); err != nil {
			t.Fatalf("record the boot of run %s: %v", run, err)
		}
		if got := textRows(t, pool, firstBoot); !slices.Equal(got, []string{"LEGION true"}) {
			t.Fatalf("after the boot of run %s the flow boots are %q, want LEGION's one row at the start of its first boot under this release",
				run, got)
		}
	}
	if got := textRows(t, pool, `select count(*)::text from daemon_boot d where exists (select 1 from design_gate_verdict_boots m where m.boot = d.id)`); !slices.Equal(got, []string{"2"}) {
		t.Fatalf("the store holds %q boots of this release, want 2: the check above read no second boot", got)
	}
}
