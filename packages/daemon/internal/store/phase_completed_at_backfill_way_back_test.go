package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

func TestTheBackfillsWayBackRestoresTheDatabaseBeforeIt(t *testing.T) {
	t.Parallel()
	seeded := func(t *testing.T) *Store {
		t.Helper()
		st := emptyStore(t)
		migrateThrough(t, st, migrations.PhaseCompletedAtBackfill-1)
		for _, statement := range []string{
			`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ('LEGION-208', 'LEGION-208', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`,
			`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
				values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', 'c-old', '', 'default', 2)`,
			`insert into phases (issue, role, claim, handoff_commit, handoff_record, verdict, step_task, step_place, entry_raised_at)
				values ('LEGION-208', 'reviewer', 'legion-LEGION-208-reviewer', '', 'rec-1', '', 'default', 4, '2026-12-02 09:30:00+00')`,
			`insert into phases (issue, role, claim, handoff_commit, handoff_record, verdict, step_task, step_place)
				values ('LEGION-208', 'implementer', 'legion-LEGION-208-implementer', '', 'rec-retro', '', 'default', 0)`,
			`insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
				values ('LEGION-208', 'planner', 'legion-LEGION-208-planner', 'c-plan', '', '', 0)`,
		} {
			if _, err := st.Pool().Exec(context.Background(), statement); err != nil {
				t.Fatalf("%s: %v", statement, err)
			}
		}
		return st
	}
	t.Run("round trip", func(t *testing.T) {
		t.Parallel()
		block := wayBackOf(t, migrations.PhaseCompletedAtBackfill, "the release before the backfill of completion times")
		backExtra, backMissing, againExtra, againMissing := roundTrip(t, seeded(t), migrations.PhaseCompletedAtBackfill, block)
		if len(backExtra)+len(backMissing) != 0 {
			t.Errorf("after the way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
		}
		if len(againExtra)+len(againMissing) != 0 {
			t.Errorf("after the migration up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
		}
	})
	t.Run("control: a way back that leaves the times set", func(t *testing.T) {
		t.Parallel()
		block := wayBackOf(t, migrations.PhaseCompletedAtBackfill, "the release before the backfill of completion times")
		update := block[strings.Index(block, "update phases"):]
		update = update[:strings.Index(update, ";")+1]
		broken := strings.Replace(block, update, "", 1)
		if broken == block {
			t.Fatal("the way back holds no update to cut out")
		}
		backExtra, _, _, _ := roundTrip(t, seeded(t), migrations.PhaseCompletedAtBackfill, broken)
		if !slices.ContainsFunc(backExtra, func(line string) bool { return strings.HasPrefix(line, "row phases ") }) {
			t.Fatalf("the broken way back left %q beside the database before it, want the phases rows it left set reported", backExtra)
		}
	})
}
