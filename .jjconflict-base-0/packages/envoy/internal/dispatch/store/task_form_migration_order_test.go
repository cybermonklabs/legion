package store

import (
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestTaskFormGraphMigrationOrder(t *testing.T) {
	t.Parallel()
	const read = "20261225031719_graph_supertags_task_form_read"
	const write = "20261225031906_graph_supertags_task_form_write"
	const defect = "20261225092945_graph_supertags_task_defect"
	defectDir := os.Getenv("DISPATCH_TEST_DEFECT_MIGRATIONS")
	defectSQL := func(suffix string) string {
		t.Helper()
		name := defect + suffix + ".sql"
		if defectDir == "" {
			body, err := migrationFiles.ReadFile("migrations/" + name)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				t.Fatal(err)
			}
			return string(body)
		}
		body, err := os.ReadFile(filepath.Join(defectDir, name))
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("%s SHA-256 %x", name, sha256.Sum256(body))
		return string(body)
	}
	defectUp, defectDown := defectSQL(".up"), defectSQL(".down")
	for _, defectFirst := range []bool{true, false} {
		if !defectFirst && defectUp == "" {
			continue
		}
		name := "engine_first"
		if defectFirst {
			name = "defect_first"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			db := openMigratedTestStore(t, 20261225031718)
			apply := func(name, sql string) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql); err != nil {
					t.Fatalf("apply %s: %v", name, err)
				}
			}
			value := func(kind, id, key, want string) {
				t.Helper()
				var node, tuple string
				err := db.Pool.QueryRow(ctx, `select coalesce(n.attributes->>$3, ''), coalesce((
					select to_id from graph_tuples where from_kind = $1 and from_id = $2
					and kind = $3 and to_kind = 'value' and asserted order by seq desc limit 1), '')
					from graph_nodes n where n.kind = $1 and n.id = $2`, kind, id, key).Scan(&node, &tuple)
				if err != nil || node != want || tuple != want {
					t.Errorf("%s/%s %s: node=%q tuple=%q, want %q (read: %v)", kind, id, key, node, tuple, want, err)
				}
			}
			positionGroups := func() []string {
				t.Helper()
				var got []string
				err := db.Pool.QueryRow(ctx, `select array_agg(ids order by position) from (
					select (attributes->>'position')::integer as position, string_agg(id, '+' order by id) as ids
					from graph_nodes where kind = 'attribute' and id like 'plan_task/%' and state = 'live'
					group by 1) positions`).Scan(&got)
				if err != nil || len(got) < 13 {
					t.Fatalf("read plan_task positions: %v (%v)", got, err)
				}
				return got[13:]
			}
			tupleCount := func() int {
				t.Helper()
				var count int
				if err := db.Pool.QueryRow(ctx, `select count(*) from graph_tuples`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			assertEngine := func(checkGate string) {
				t.Helper()
				for _, id := range []string{"ask", "callout", "check", "component", "conclusion", "decision", "plan_role", "plan_task", "reading", "requirement"} {
					value("supertag", id, "version", "25")
				}
				value("attribute", "check/job", "creatable_since", checkGate)
				value("supertag", "component", "creatable_since", "26")
				value("attribute", "plan_task/needs", "issue_tree_creatable_since", "26")
				value("attribute", "plan_task/attests", "creatable_since", "25")
				for _, field := range []string{"role", "agent", "model"} {
					id := "plan_task/" + field
					value("attribute", id, "kind", "string")
					value("attribute", id, "name", field)
					value("attribute", id, "store_name", field)
					value("attribute", id, "since", "24")
					value("attribute", id, "creatable_since", "25")
				}
			}
			value("supertag", "plan_task", "version", "23")
			value("attribute", "plan_task/needs", "issue_tree_creatable_since", "24")
			if extras := positionGroups(); len(extras) != 0 {
				t.Fatalf("schema 23 already holds extra task fields: %v", extras)
			}
			if defectFirst {
				if defectUp != "" {
					apply(defect, defectUp)
				} else {
					apply("seed schema-24 gates and attribute", taskFormDefectSeed)
				}
			}
			applyMigrationFile(t, db, read+".up.sql")
			applyMigrationFile(t, db, write+".up.sql")
			if !defectFirst {
				apply(defect, defectUp)
			}
			assertEngine("26")
			want := []string{"plan_task/role", "plan_task/agent", "plan_task/model", "plan_task/fixes_defect"}
			if defectFirst {
				want = []string{"plan_task/fixes_defect", "plan_task/role", "plan_task/agent", "plan_task/model"}
			}
			got := positionGroups()
			if !slices.Equal(got, want) {
				t.Errorf("positions after the existing fields (a '+' marks a duplicate position): got %v, want %v", got, want)
			}
			for i, id := range want {
				value("attribute", id, "position", strconv.Itoa(13+i))
			}
			value("attribute", "plan_task/fixes_defect", "creatable_since", "24")
			if t.Failed() {
				return
			}
			t.Logf("schema 25, gates check/component/needs/attests=26/26/26/25, positions 13–16: %v", got)
			readDown, err := migrationFiles.ReadFile("migrations/" + read + ".down.sql")
			if err != nil {
				t.Fatal(err)
			}
			before := tupleCount()
			_, err = db.Pool.Exec(ctx, string(readDown))
			var refused *pgconn.PgError
			if !errors.As(err, &refused) || refused.Code != pgerrcode.ObjectNotInPrerequisiteState || tupleCount() != before {
				t.Fatalf("reader rollback before writer rollback: %v, want refusal with no graph writes", err)
			}
			apply("later check and component gates", `
				with changed as (
					update graph_nodes set attributes = jsonb_set(attributes, '{creatable_since}', '27')
					where kind = 'attribute' and id = 'check/job' returning id
				)
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
				select 'attribute', id, 'creatable_since', 'value', '27', now(),
					'{"kind":"system","id":"later-check-writer"}'::jsonb, 0, true from changed
				union all
				select 'supertag', 'component', 'creatable_since', 'value', '26', now(),
					'{"kind":"system","id":"later-component-writer"}', 0, true`)
			before = tupleCount()
			applyMigrationFile(t, db, read+".up.sql")
			applyMigrationFile(t, db, write+".up.sql")
			if !defectFirst {
				apply(defect, defectUp)
			}
			if after := tupleCount(); after != before || !slices.Equal(positionGroups(), want) {
				t.Errorf("retry changed graph: tuple count %d -> %d, positions %v", before, after, positionGroups())
			}
			assertEngine("27")
			if defectDown != "" {
				apply(defect+" down", defectDown)
				assertEngine("27")
				if got := positionGroups(); !slices.Equal(got, []string{"plan_task/role", "plan_task/agent", "plan_task/model"}) {
					t.Errorf("after defect down: got %v, want role, agent, model", got)
				}
				t.Log("defect down preserved engine fields, gates and version")
				apply(defect, defectUp)
			}
			applyMigrationFile(t, db, write+".down.sql")
			applyMigrationFile(t, db, read+".down.sql")
			value("supertag", "plan_task", "version", "24")
			value("attribute", "plan_task/fixes_defect", "creatable_since", "24")
			value("attribute", "plan_task/needs", "issue_tree_creatable_since", "25")
			value("attribute", "check/job", "creatable_since", "27")
			value("supertag", "component", "creatable_since", "26")
			if got := positionGroups(); !slices.Equal(got, []string{"plan_task/fixes_defect"}) {
				t.Errorf("after engine down: got %v, want only fixes_defect", got)
			}
			t.Log("engine down preserved the defect field, schema 24 and the two later gate assertions")
		})
	}
}

const taskFormDefectSeed = `
with changed as (
    update graph_nodes set attributes = attributes || case
        when kind = 'supertag' and id = 'component' then '{"version":24,"creatable_since":25}'::jsonb
        when kind = 'supertag' then '{"version":24}'::jsonb
        when id = 'plan_task/needs' then '{"issue_tree_creatable_since":25}'::jsonb
        else '{"creatable_since":25}'::jsonb end
    where kind = 'supertag' and attributes @> '{"block_type":true,"version":23}'
       or kind = 'attribute' and id in ('check/job', 'plan_task/needs', 'plan_task/attests')
    returning kind, id, attributes
)
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
select c.kind, c.id, m.key, 'value', m.value, now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true
from changed c cross join lateral jsonb_each_text(c.attributes) m
where m.key in ('version', 'creatable_since', 'issue_tree_creatable_since');
insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
values ('attribute', 'plan_task/fixes_defect', 'attribute', 'project', 'live',
    '{"position":13,"creatable_since":24}', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0);
insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
values ('attribute', 'plan_task/fixes_defect', 'position', 'value', '13', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true),
       ('attribute', 'plan_task/fixes_defect', 'creatable_since', 'value', '24', now(), '{"kind":"system","id":"block-schema-plan-task-defect"}', 0, true);
`
