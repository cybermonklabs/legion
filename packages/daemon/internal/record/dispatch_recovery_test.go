package record

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
)

func TestDispatchRecoveryPublishesWholeGenerationsAndRollsBackOnlyPublishedRows(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	r := NewStore()
	ctx := t.Context()
	const project, base, added, abandoned = "LEGION", "LEGION-1", "LEGION-2", "LEGION-3"
	var generation int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, r.PutDispatchIssue(ctx, tx, DispatchReading{Key: base, Project: project, Seq: 9, Status: Carry("backlog"), Applied: true}))
		var err error
		generation, err = r.BeginDispatchRecovery(ctx, tx, project, "first")
		must(t, err)
		must(t, r.StageDispatchRecovery(ctx, tx, generation, []DispatchReading{
			{Key: base, Seq: 7, Status: Carry("done"), Labels: Carry([]string{"archived"})},
			{Key: added, Seq: 8, Status: Carry("done"), Parent: Carry(base), ClaimedBy: "session-1", ClaimSeq: 8},
		}))
		must(t, r.PutDispatchClaim(ctx, tx, added, "session-2", 10))
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := r.DispatchIssuesOf(ctx, tx, []string{base, added})
		must(t, err)
		if len(rows) != 1 || rows[0].Key != base || rows[0].Status != "backlog" || len(rows[0].Labels) != 0 {
			t.Fatalf("the initial reader must see only its base observation, got %+v", rows)
		}
		must(t, r.PublishDispatchRecovery(ctx, tx, generation))
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := r.DispatchIssuesOf(ctx, tx, []string{base, added})
		must(t, err)
		if len(rows) != 2 || rows[0].Key != base || rows[0].Status != "backlog" || !slices.Equal(rows[0].Labels, []string{"archived"}) ||
			rows[1].Key != added || rows[1].Parent != base || rows[1].ClaimedBy != "session-2" || rows[1].ClaimSeq != 10 {
			t.Fatalf("the complete mirror mixed older status or claim data with its published fields: %+v", rows)
		}
		children, err := r.DispatchChildren(ctx, tx, []string{base})
		must(t, err)
		if got := children[base]; len(got) != 1 || got[0].Key != added {
			t.Fatalf("the published child lookup returned %+v", got)
		}
		hasChild, err := r.HasDispatchChildren(ctx, tx, base)
		must(t, err)
		if !hasChild {
			t.Fatal("the published child did not appear in the existence read")
		}
		must(t, r.PutDispatchIssue(ctx, tx, DispatchReading{Key: added, Project: project, Seq: 12, Parent: Carry("LEGION-9")}))
		hasChild, err = r.HasDispatchChildren(ctx, tx, base)
		must(t, err)
		if hasChild {
			t.Fatal("the existence read returned a published parent that a newer live event replaced")
		}
		id, err := r.BeginDispatchRecovery(ctx, tx, project, "abandoned")
		must(t, err)
		must(t, r.StageDispatchRecovery(ctx, tx, id, []DispatchReading{{Key: abandoned, Seq: 11, Status: Carry("done")}}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		wayBack, err := migrations.WayBack(20261229130633)
		must(t, err)
		_, err = tx.Exec(ctx, wayBack)
		must(t, err)
		var status string
		var applied int64
		var labels []string
		must(t, tx.QueryRow(ctx, `select status, applied_seq, labels from dispatch_issues where key = $1`, base).Scan(&status, &applied, &labels))
		if status != "backlog" || applied != 9 || !slices.Equal(labels, []string{"archived"}) {
			t.Fatalf("rollback left status=%s applied=%d labels=%v in the base", status, applied, labels)
		}
		var remaining bool
		// The way back has dropped the recovery tables, so a select from one of them would end the
		// transaction with an undefined relation. to_regclass names a relation that is gone as null.
		must(t, tx.QueryRow(ctx, `select exists (select 1 from dispatch_issues where key = $1)
			or to_regclass('dispatch_recovery_generations') is not null`, abandoned).Scan(&remaining))
		if remaining {
			t.Fatal("rollback exposed an incomplete key or left the recovery schema behind")
		}
		must(t, tx.QueryRow(ctx, `select status from dispatch_issues where key = $1`, added).Scan(&status))
		if status != "done" {
			t.Errorf("the prior binary would read %s as %q, want done", added, status)
		}
	})
}

// TestARecoveryBlockerStaysClearedByANewerAdmissionRead: a listing staged at sequence 7 holds a
// blocker; the native admission read of sequence 8 then clears the blockers of the issue it owns.
// The clear leaves blockers_seq at zero so that a later reading fills the blockers again, and
// blockers_cleared_seq keeps the sequence of the clear. Both the mirror read and the fold compare
// the staged row against that sequence, so neither brings the blocker of sequence 7 back. The
// control is the staged row of a second key the clear never touched, whose blocker the same mirror
// read and the same fold do carry. Its staged row is newer than its base row and names another
// blocker, so the control passes only where the mirror read and the fold take the staged row.
func TestARecoveryBlockerStaysClearedByANewerAdmissionRead(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	r := NewStore()
	ctx := t.Context()
	const project, cleared, kept, blocker, staged = "LEGION", "LEGION-1", "LEGION-4", "LEGION-2", "LEGION-3"
	inTx(t, st, func(tx pgx.Tx) {
		for _, key := range []string{cleared, kept} {
			must(t, r.PutDispatchIssue(ctx, tx, DispatchReading{Key: key, Project: project, Seq: 7,
				Status: Carry("todo"), Blockers: Carry([]string{blocker})}))
		}
		generation, err := r.BeginDispatchRecovery(ctx, tx, project, "listing")
		must(t, err)
		must(t, r.StageDispatchRecovery(ctx, tx, generation, []DispatchReading{
			{Key: cleared, Seq: 7, Status: Carry("todo"), Blockers: Carry([]string{blocker})},
			{Key: kept, Seq: 9, Status: Carry("todo"), Blockers: Carry([]string{staged})},
		}))
		must(t, r.PublishDispatchRecovery(ctx, tx, generation))
	})
	blockersOf := func(tx pgx.Tx, where string) map[string][]string {
		t.Helper()
		rows, err := r.DispatchIssuesOf(ctx, tx, []string{cleared, kept})
		must(t, err)
		held := map[string][]string{}
		for _, row := range rows {
			held[row.Key] = row.Blockers
		}
		if len(held) != 2 {
			t.Fatalf("the mirror read %s returned %d rows, want both keys: %+v", where, len(held), held)
		}
		return held
	}
	inTx(t, st, func(tx pgx.Tx) {
		got := blockersOf(tx, "before the clear")
		if !slices.Equal(got[cleared], []string{blocker}) {
			t.Fatalf("the staged blocker of %s before the clear = %v, want %q: the test would prove nothing", cleared, got[cleared], blocker)
		}
		if !slices.Equal(got[kept], []string{staged}) {
			t.Fatalf("the mirror read of %s before the clear = %v, want %q, its newer staged blocker: the control would prove nothing", kept, got[kept], staged)
		}
		must(t, r.PutDispatchIssue(ctx, tx, DispatchReading{Key: cleared, Project: project, Seq: 8,
			Status: Carry("done"), ClearBlockers: true}))
		got = blockersOf(tx, "after the clear")
		if len(got[cleared]) != 0 {
			t.Errorf("the mirror read of %s after the clear of sequence 8 = %v, want no blocker: the staged row of sequence 7 is older", cleared, got[cleared])
		}
		if !slices.Equal(got[kept], []string{staged}) {
			t.Errorf("the mirror read of %s, which no clear touched, = %v, want %q, its newer staged blocker", kept, got[kept], staged)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		for more := true; more; {
			var err error
			more, err = r.ReclaimDispatchRecovery(ctx, tx, project, 100)
			must(t, err)
		}
		var folded, carried []string
		must(t, tx.QueryRow(ctx, `select blockers from dispatch_issues where key = $1`, cleared).Scan(&folded))
		must(t, tx.QueryRow(ctx, `select blockers from dispatch_issues where key = $1`, kept).Scan(&carried))
		if len(folded) != 0 {
			t.Errorf("the base table of %s after the fold = %v, want no blocker: the clear of sequence 8 outdates the staged row", cleared, folded)
		}
		if !slices.Equal(carried, []string{staged}) {
			t.Errorf("the base table of %s after the fold = %v, want %q: the fold copies its newer staged blocker", kept, carried, staged)
		}
	})
}

func TestDispatchRecoveryKeepsTheKeyAndParentIndexPaths(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	ctx := context.Background()
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `
			insert into dispatch_issues (key, project, status, dispatch_seq, parent)
			select 'LEGION-' || n, 'LEGION', 'done', 1, 'PARENT-' || n from generate_series(1, 30000) n;
			insert into dispatch_recovery_generations (project, listing, state) values ('LEGION', 'fixture', 'published');
			insert into dispatch_recovery_rows (generation, key, seq, status, parent, blockers, labels, rank, claimed_by, claim_seq)
			select id, 'LEGION-' || n, 2, 'done', 'PARENT-' || n, '{}', '{}', '', '', 0
			from dispatch_recovery_generations cross join generate_series(1, 30000) n;
			analyze dispatch_issues; analyze dispatch_recovery_generations; analyze dispatch_recovery_rows;`)
		must(t, err)
		for _, tc := range []struct {
			name, query string
			arg         any
			want        []string
		}{
			{"keys", fmt.Sprintf(dispatchIssueSelect, `select unnest($1::text[])
				union select unnest(judged.blockers) from dispatch_mirror_rows($1) judged`) + ` where i.project is not null order by i.key`,
				[]string{"LEGION-1000"}, []string{"dispatch_issues_pkey", "dispatch_recovery_rows_key"}},
			{"parents", fmt.Sprintf(dispatchIssueSelect, dispatchKeysUnderParents) + ` where i.parent = any($1) order by i.key`,
				[]string{"PARENT-1000"}, []string{"dispatch_issues_parent", "dispatch_recovery_rows_parent"}},
			{"child existence", hasDispatchChildrenSQL, "PARENT-1000", []string{"dispatch_issues_parent", "dispatch_recovery_rows_parent"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, generic := range []bool{false, true} {
					var plan json.RawMessage
					if generic {
						results, err := tx.Conn().PgConn().Exec(ctx, `explain (generic_plan, format json) `+tc.query).ReadAll()
						must(t, err)
						if len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1 {
							t.Fatalf("PostgreSQL did not return a single generic plan: %+v", results)
						}
						plan = results[0].Rows[0][0]
					} else {
						must(t, tx.QueryRow(ctx, `explain (format json) `+tc.query, tc.arg).Scan(&plan))
					}
					var roots []struct{ Plan json.RawMessage }
					must(t, json.Unmarshal(plan, &roots))
					if len(roots) != 1 || len(roots[0].Plan) == 0 {
						t.Fatalf("PostgreSQL did not return a single plan: %s", plan)
					}
					nodes := pgplan.Nodes(t, roots[0].Plan)
					for _, index := range tc.want {
						if !slices.ContainsFunc(nodes, func(node pgplan.Node) bool {
							return node.Index == index && node.IndexCond != ""
						}) {
							t.Errorf("the populated mirror plan (generic=%v) did not bound %s by its index: %s", generic, index, plan)
						}
					}
				}
			})
		}
	})
}
