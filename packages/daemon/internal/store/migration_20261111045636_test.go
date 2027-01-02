package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

const experimentAssignmentsVersion = 20261111045636

func TestTheStoreRefusesToRetireAnUncopiedMemoryCarry(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	ctx := t.Context()
	const retirement = 20270102072155
	migrateThrough(t, store, retirement-1)
	if _, err := store.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, memory_carried)
		values ('LEGION-407', 'LEGION-407', 'LEGION', 'root', 'admitted', 1, 'in_progress', 'A', 1, true)`); err != nil {
		t.Fatal(err)
	}
	var refusal interface{ SQLState() string }
	if _, err := store.Migrate(ctx); !errors.As(err, &refusal) || refusal.SQLState() != "23514" {
		t.Fatalf("migrate with an uncopied memory mark: %v, want check violation", err)
	}
	var carried bool
	if err := store.Pool().QueryRow(ctx, `select memory_carried from issues where key = 'LEGION-407'`).Scan(&carried); err != nil || !carried {
		t.Fatalf("memory mark after refusal: %t, %v, want the original true mark", carried, err)
	}
	if got := timesRecorded(t, store, retirement); got != 0 {
		t.Fatalf("retirement recorded after refusal: %d, want zero", got)
	}
	if _, err := store.Pool().Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit, carried)
		values ('LEGION-407', 'memory', 'tree', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate with the memory mark copied: %v", err)
	}
	if got := timesRecorded(t, store, retirement); got != 1 {
		t.Fatalf("retirement recorded after the copy was restored: %d, want one", got)
	}
	if err := store.Pool().QueryRow(ctx, `select carried from experiment_assignments
		where issue_key = 'LEGION-407' and experiment = 'memory' and unit = 'tree'`).Scan(&carried); err != nil || !carried {
		t.Fatalf("assignment after retirement: %t, %v, want the original true mark", carried, err)
	}
}

func TestTheMemoryDrawIsCopiedIntoTheAssignmentsBy20261111045636(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, experimentAssignmentsVersion-1)

	drawnAt := time.Date(2026, 11, 11, 4, 56, 36, 0, time.UTC)
	trees := []struct {
		key, group, mode      string
		at                    *time.Time
		carried               bool
		lifecycle             bool
		holds                 bool
		wantUnit              string
		wantVariant, wantMode string
		wantDrawnAt           *time.Time
		wantCarried           bool
	}{
		{key: "LEGION-401", group: "memory", mode: "random", at: &drawnAt, lifecycle: true,
			holds: true, wantUnit: "tree", wantVariant: "memory", wantMode: "random", wantDrawnAt: &drawnAt},
		{key: "LEGION-402", group: "none", mode: "off", at: &drawnAt, lifecycle: true,
			holds: true, wantUnit: "tree", wantVariant: "", wantMode: "off", wantDrawnAt: &drawnAt},
		{key: "LEGION-403", group: "memory", mode: "random", at: &drawnAt, carried: true, lifecycle: true,
			holds: true, wantUnit: "tree", wantVariant: "memory", wantMode: "random", wantDrawnAt: &drawnAt, wantCarried: true},
		{key: "LEGION-404", carried: true, lifecycle: true,
			holds: true, wantUnit: "tree", wantVariant: "", wantMode: "", wantDrawnAt: nil, wantCarried: true},
		{key: "LEGION-405", lifecycle: true},
		{key: "LEGION-406"},
	}
	for _, tree := range trees {
		if _, err := store.Pool().Exec(ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			 memory_group, memory_draw_mode, memory_drawn_at, memory_carried)
			values ($1, $1, 'LEGION', 'root', 'admitted', 1, 'in_progress', 'A', 1, $2, $3, $4, $5)`,
			tree.key, tree.group, tree.mode, tree.at, tree.carried); err != nil {
			t.Fatalf("record %s as a release without this change leaves it: %v", tree.key, err)
		}
		if !tree.lifecycle {
			continue
		}
		if _, err := store.Pool().Exec(ctx, `insert into tree_lifecycles (project, tree, epoch, authority)
			values ('legion', $1, 1, 'workflow')`, tree.key); err != nil {
			t.Fatalf("open the tree %s: %v", tree.key, err)
		}
	}

	if _, err := store.Pool().Exec(ctx, `insert into experiment_assignments (issue_key, experiment, unit)
		values ('LEGION-401', 'memory', 'tree')`); err == nil {
		t.Fatal("an insert into experiment_assignments passed before the migration, want the table to be this migration's")
	}

	if applied := migrateThrough(t, store, experimentAssignmentsVersion); applied != 1 {
		t.Fatalf("apply the experiment assignment migration: applied %d migrations, want 1", applied)
	}

	var group, mode string
	var at *time.Time
	var carried bool
	if err := store.Pool().QueryRow(ctx, `select memory_group, memory_draw_mode, memory_drawn_at, memory_carried
		from issues where key = 'LEGION-403'`).Scan(&group, &mode, &at, &carried); err != nil {
		t.Fatalf("read the memory columns of LEGION-403 back: %v", err)
	}
	if group != "memory" || mode != "random" || at == nil || !at.UTC().Equal(drawnAt) || !carried {
		t.Errorf("LEGION-403 carries group %q drawn as %q at %v, carried %t, want its row untouched", group, mode, at, carried)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the experiment assignments: %v", err)
	}

	count := 0
	for _, tree := range trees {
		var unit, variant, mode string
		var at *time.Time
		var carried bool
		err := store.Pool().QueryRow(ctx, `select unit, variant, mode, drawn_at, carried
			from experiment_assignments where issue_key = $1 and experiment = 'memory'`, tree.key).
			Scan(&unit, &variant, &mode, &at, &carried)
		holds := !errors.Is(err, pgx.ErrNoRows)
		if err != nil && holds {
			t.Fatalf("read the assignment of %s back: %v", tree.key, err)
		}
		count++
		switch {
		case tree.holds && !holds:
			t.Errorf("%s holds no assignment after the migration, want the memory draw it carries copied", tree.key)
		case !tree.holds && holds:
			t.Errorf("%s holds an assignment at variant %q after the migration, want none: it was neither drawn for nor settled", tree.key, variant)
		case holds:
			if unit != tree.wantUnit || variant != tree.wantVariant || mode != tree.wantMode || carried != tree.wantCarried {
				t.Errorf("%s holds unit %q variant %q mode %q carried %t, want unit %q variant %q mode %q carried %t",
					tree.key, unit, variant, mode, carried, tree.wantUnit, tree.wantVariant, tree.wantMode, tree.wantCarried)
			}
			switch {
			case tree.wantDrawnAt == nil && at != nil:
				t.Errorf("%s was drawn at %v, want no instant: its hand-over settled it with no draw", tree.key, at)
			case tree.wantDrawnAt != nil && (at == nil || !at.UTC().Equal(*tree.wantDrawnAt)):
				t.Errorf("%s was drawn at %v, want the instant %v its draw carries", tree.key, at, tree.wantDrawnAt)
			}
		}
		if tree.holds != holds {
			continue
		}
		var group, oldMode string
		var oldAt *time.Time
		if err := store.Pool().QueryRow(ctx, `select memory_group, memory_draw_mode, memory_drawn_at
			from issues where key = $1`, tree.key).Scan(&group, &oldMode, &oldAt); err != nil {
			t.Fatalf("read the memory columns of %s back: %v", tree.key, err)
		}
		wantGroup, wantMode, wantAt := baseMemoryFields(group, oldMode, oldAt)
		gotGroup, gotMode, gotAt := projectedMemoryFields(holds, variant, mode, at)
		if gotGroup != wantGroup || gotMode != wantMode || !sameInstant(gotAt, wantAt) {
			t.Errorf("%s reads back as group %q drawn as %q at %v, want the %q, %q, %v a release without this change answered",
				tree.key, gotGroup, gotMode, gotAt, wantGroup, wantMode, wantAt)
		}
	}
	if count < len(trees) {
		t.Fatalf("the test read %d trees back, want all %d: every shape the back-fill meets is read by name", count, len(trees))
	}
}

func baseMemoryFields(group, mode string, at *time.Time) (string, string, *time.Time) {
	if group == "" {
		return "", "", nil
	}
	return group, mode, at
}

func projectedMemoryFields(holds bool, variant, mode string, at *time.Time) (string, string, *time.Time) {
	if !holds || at == nil {
		return "", "", nil
	}
	if variant == "memory" {
		return variant, mode, at
	}
	return "none", mode, at
}

func sameInstant(got, want *time.Time) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return got.UTC().Equal(want.UTC())
}
