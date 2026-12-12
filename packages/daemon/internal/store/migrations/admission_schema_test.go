package migrations_test

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestMain(m *testing.M) { os.Exit(testpg.Main("legion_admission_schema", m.Run)) }

func TestTheSlotsProjectIsTheIssuesProject(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testpg.CloneStore(t, "slot_project")
	pool := st.Pool()
	for i, row := range []struct{ key, project string }{{"AAA-1", "AAA"}, {"BBB-1", "BBB"}} {
		if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values ($1,$1,$2,'','admitted',1,'todo','',0)`, row.key, row.project); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1,$2,now())`, row.key, i); err != nil {
			t.Fatal(err)
		}
	}
	var total, matching int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where s.project = i.project) from slots s join issues i on i.key = s.issue`).Scan(&total, &matching); err != nil {
		t.Fatal(err)
	}
	if total != 2 || matching != 2 {
		t.Fatalf("slot projects: %d of %d match, want 2 of 2", matching, total)
	}
}

func TestTheSlotsGenerationIsBackfilledFromItsIssue(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := testpg.CloneStore(t, "slot_backfill")
	pool := st.Pool()
	all, err := migrations.All()
	if err != nil { t.Fatal(err) }
	var sql string
	for _, m := range all {
		if strings.HasSuffix(m.Name, "_slots_project.up.sql") { sql = m.SQL }
	}
	if sql == "" { t.Fatal("slots project migration not found") }
	if _, err := pool.Exec(ctx, `alter table slots drop column project, drop column generation, drop column kind`); err != nil { t.Fatal(err) }
	if _, err := pool.Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values ('AAA-1','AAA-1','AAA','','admitted',7,'todo','',0); insert into slots (issue, index, admitted_at) values ('AAA-1',0,now())`); err != nil { t.Fatal(err) }
	if _, err := pool.Exec(ctx, sql); err != nil { t.Fatal(err) }
	var generation int64
	if err := pool.QueryRow(ctx, `select generation from slots where issue = 'AAA-1'`).Scan(&generation); err != nil { t.Fatal(err) }
	if generation != 7 { t.Fatalf("generation = %d, want 7", generation) }
}

func TestAnAdmissionOweNamesATreeOnlyWhenReadmitted(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testpg.CloneStore(t, "owe_tree").Pool()
	for _, row := range []struct{ kind string; tree any; valid bool }{
		{"event", nil, true}, {"readmitted", "AAA-1", true},
		{"event", "AAA-1", false}, {"readmitted", nil, false},
	} {
		_, err := pool.Exec(ctx, `insert into admission_owes (project, kind, wrote, tree) values ('AAA',$1,false,$2)`, row.kind, row.tree)
		if row.valid && err != nil { t.Errorf("%s tree %v refused: %v", row.kind, row.tree, err) }
		if !row.valid {
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "23514" { t.Errorf("%s tree %v: got %v, want check violation", row.kind, row.tree, err) }
		}
	}
}
