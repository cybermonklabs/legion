package api

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The setting is a row of its project even when read directly, without a join to projects.
// Dropping its policy makes bob read and update HUSH's setting; the HTTP rank tests separately
// hold hidden inputs to being absent from the rank, read_set and hidden_inputs.
func TestProjectRankOrdersFollowTheirProjectsRowSecurity(t *testing.T) {
	t.Parallel()
	w := newRLSWorld(t)
	storeRankOrder(t, w.database, rlsOpen, "priority_first")
	storeRankOrder(t, w.database, rlsHush, "board_rank_alone")
	for _, row := range []struct {
		person string
		want   []string
	}{
		{rlsMember, []string{rlsOpen}},
		{rlsOwner, []string{rlsHush, rlsOpen}},
	} {
		ctx := store.WithViewer(t.Context(), personViewer(t, w.database, row.person))
		rows, err := w.deps.Store.Pool.Query(ctx, `select project_key from project_rank_orders
			where project_key = any($1) order by project_key`, []string{rlsOpen, rlsHush})
		if err != nil {
			t.Fatalf("read rank settings as %s: %v", row.person, err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil || !slices.Equal(got, row.want) {
			t.Errorf("%s reads rank settings of %v (%v), want %v", row.person, got, err, row.want)
		}
	}
	ctx := store.WithViewer(t.Context(), personViewer(t, w.database, rlsMember))
	updated, err := w.deps.Store.Pool.Exec(ctx, `update project_rank_orders set rank_order = 'priority_first'
		where project_key = $1`, rlsHush)
	if err != nil || updated.RowsAffected() != 0 {
		t.Errorf("bob updates %d hidden rank settings (%v), want none", updated.RowsAffected(), err)
	}
}
