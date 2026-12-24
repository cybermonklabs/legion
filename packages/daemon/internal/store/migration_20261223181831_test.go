package store

import (
	"slices"
	"strings"
	"testing"
)

const flowMemberRestartsRelease = "the release that restarts a deferred member in rank order"

const flowRestartColumn = `select count(*)::text from information_schema.columns
	where table_schema = current_schema() and table_name = 'issues' and column_name = 'flow_restart_owed'`

func TestTheFlowMemberRestartsWayBackWaitsForTheObligationsToDrain(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, flowMemberRestartsVersion)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, flow_restart_owed) values
		('LEGION-301', 'LEGION-301', 'LEGION', 'root', 'implementing', 2, 'in_progress', 'A', 1, false),
		('LEGION-302', 'LEGION-301', 'LEGION', 'deferred member', 'implementing', 2, 'in_progress', 'B', 1, true)`)
	back := wayBackOf(t, flowMemberRestartsVersion, flowMemberRestartsRelease)
	if _, err := st.Pool().Exec(t.Context(), back); err == nil || !strings.Contains(err.Error(), "drain") {
		t.Fatalf("way back with LEGION-302's restart obligation outstanding: got %v and restart columns %v, want a refusal that names the drain",
			err, rowsAsText(t, st, flowRestartColumn))
	}
	if got := rowsAsText(t, st, `select key from issues where flow_restart_owed`); !slices.Equal(got, []string{"LEGION-302"}) {
		t.Fatalf("after the refused way back: got owed restarts %v, want [LEGION-302] kept", got)
	}
	execAll(t, st, `update issues set flow_restart_owed = false where key = 'LEGION-302'`)
	for range 2 {
		execAll(t, st, back)
	}
	if got := rowsAsText(t, st, flowRestartColumn); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("way back after the drain: got %v restart columns, want 0", got)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, flowMemberRestartsVersion); len(got) != 0 {
		t.Fatalf("way back after the drain: got version rows %v, want none", got)
	}
}
