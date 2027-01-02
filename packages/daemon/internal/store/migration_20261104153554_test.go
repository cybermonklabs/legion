package store

import (
	"context"
	"testing"
	"time"
)

const issueMemoryCarriedVersion = 20261104153554

func TestThePreviousReleasesHandOversAreCarriedBy20261104153554(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, issueMemoryCarriedVersion-1)

	for _, row := range []struct {
		key, project, from string
		drawn              bool
	}{
		{key: "LEGION-301", project: "LEGION-X", from: "LEGION-200"},
		{key: "LEGION-302", project: "LEGION", from: "LEGION-201"},
		{key: "LEGION-303", project: "LEGION", from: ""},
		{key: "LEGION-304", project: "LEGION", from: "LEGION-202"},
		{key: "LEGION-305", project: "Acme Widgets", from: "LEGION-203", drawn: true},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, handed_over_from)
			values ($1, $1, $2, 'root', 'admitted', 1, 'in_progress', 'A', 1, $3)`,
			row.key, row.project, row.from); err != nil {
			t.Fatalf("record %s as the previous release leaves it: %v", row.key, err)
		}
		if !row.drawn {
			continue
		}
		at := time.Date(2026, 11, 4, 15, 35, 54, 0, time.UTC)
		if _, err := store.Pool().Exec(ctx, `update issues set memory_group = 'memory',
			memory_draw_mode = 'random', memory_drawn_at = $2 where key = $1`, row.key, at); err != nil {
			t.Fatalf("give %s a draw of its own: %v", row.key, err)
		}
	}
	for _, life := range []struct{ project, tree string }{
		{project: "legionx", tree: "LEGION-200"},
		{project: "acmewidgets", tree: "LEGION-202"},
		{project: "acmewidgets", tree: "LEGION-203"},
	} {
		if _, err := store.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority)
			values ($1, $2, 1, 'workflow')`, life.project, life.tree); err != nil {
			t.Fatalf("open the tree %s of %s: %v", life.tree, life.project, err)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the hand-over's answer: %v", err)
	}

	var opened, unopened, noTree, otherProject, drawn bool
	if err := store.Pool().QueryRow(ctx, `select
		coalesce((select carried from experiment_assignments where experiment = 'memory' and issue_key = 'LEGION-301'), false),
		coalesce((select carried from experiment_assignments where experiment = 'memory' and issue_key = 'LEGION-302'), false),
		coalesce((select carried from experiment_assignments where experiment = 'memory' and issue_key = 'LEGION-303'), false),
		coalesce((select carried from experiment_assignments where experiment = 'memory' and issue_key = 'LEGION-304'), false),
		coalesce((select carried from experiment_assignments where experiment = 'memory' and issue_key = 'LEGION-305'), false)`).
		Scan(&opened, &unopened, &noTree, &otherProject, &drawn); err != nil {
		t.Fatalf("read the carried memory marks after upgrade: %v", err)
	}
	if !opened {
		t.Errorf("a child the previous release handed over out of the opened tree LEGION-200 carries false, "+
			"want the backfill to settle it: its first open would draw it otherwise (project %q, token legionx)", "LEGION-X")
	}
	if unopened {
		t.Error("a child handed over out of LEGION-201, a tree with no lifecycle row, carries true, " +
			"want false: nothing was ever opened to hand an answer over, so its own first open draws it")
	}
	if noTree {
		t.Error("a root with an empty handed_over_from carries true, want false: it left no tree")
	}
	if otherProject {
		t.Error("a child whose old tree's key holds a lifecycle row under another project's token carries true, " +
			"want false: the row is matched on the project's token as well as the tree")
	}
	if drawn {
		t.Error("a root that already carries a draw of its own carries true, " +
			"want the backfill to leave a settled draw alone")
	}

	var group, mode string
	var drawnAt *time.Time
	if err := store.Pool().QueryRow(ctx, `select memory_group, memory_draw_mode, memory_drawn_at
		from issues where key = 'LEGION-305'`).Scan(&group, &mode, &drawnAt); err != nil {
		t.Fatalf("read the draw of LEGION-305 back: %v", err)
	}
	if group != "memory" || mode != "random" || drawnAt == nil {
		t.Errorf("LEGION-305 carries group %q drawn as %q at %v, want its own draw kept", group, mode, drawnAt)
	}
	var drawsLeft int
	if err := store.Pool().QueryRow(ctx, `select count(*) from issues
		where key <> 'LEGION-305' and (memory_group <> '' or memory_draw_mode <> '' or memory_drawn_at is not null)`).
		Scan(&drawsLeft); err != nil {
		t.Fatalf("count the draws the backfill wrote: %v", err)
	}
	if drawsLeft != 0 {
		t.Errorf("%d rows the backfill settled carry a draw, want none: those old trees ran with no memory, "+
			"so the carry is the mark alone", drawsLeft)
	}
}
