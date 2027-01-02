package daemon

import (
	"context"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestABootAppliesItsBootFactAndTheOwnersAcceptanceRepairBesideItsFirstRosterPass(t *testing.T) {
	t.Parallel()
	rig := newCheckWakeRig(t)
	rig.boot(t)

	var boot int64
	if err := rig.pool.QueryRow(context.Background(), `select max(id) from daemon_boot where project = $1`, rig.cfg.Project).Scan(&boot); err != nil {
		t.Fatalf("read the boot's ID: %v", err)
	}
	_, booted := (&workflowRuntime{dispatchProject: rig.cfg.Project}).bootFact(boot)
	pass := bootPassEvent(rig.cfg.Project, boot)
	if pass == booted {
		t.Errorf("the first task roster pass marks its end as %s, the boot fact's own event: a pass that ends first leaves the boot fact a duplicate that applies nothing", pass)
	}
	want := []string{booted, pass, "owners-acceptance-repair:" + rig.cfg.Project}
	slices.Sort(want)
	testwait.Until(t, "the boot fact, the first task roster pass's mark and the owners' acceptance repair, each processed", func() ([]string, bool) {
		got := textRows(t, rig.pool, `select event_id from processed_events where source = 'daemon' and event_id = any($1)`, want)
		slices.Sort(got)
		return got, slices.Equal(got, want)
	})
}
