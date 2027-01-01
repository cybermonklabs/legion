//go:build testhooks

package testserver

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var taskWorkflowTemplate *taskWorkflowFixture

// UseTaskWorkflowFixtureCopies lets a package's TestMain select a fresh template for each test binary under its initial block schema.
func UseTaskWorkflowFixtureCopies() {
	taskWorkflowTemplate = &taskWorkflowFixture{schema: pmdoc.ServedSchema()}
}

type taskWorkflowFixture struct {
	schema pmdoc.Schema
	issue  apitest.TourIssue
	keys   int32
	rows   []fixtureRelation
	check  sync.Once
	err    error
}

func (f *taskWorkflowFixture) open(t *testing.T) (*RouteTour, apitest.TourIssue) {
	t.Helper()
	database := storetest.OpenFilled(t, storetest.Filled{
		Key: "route tour's initial task workflow issue",
		Fill: func(ctx context.Context, database *store.Store) error {
			handler, _, _, stop := NewStoppableTestServer(t, TestServerOptions{
				Store:     database,
				TestHooks: apitest.RouteTourTestHooks,
				Admins:    []string{"alice"},
				Files:     filestest.NewMemory(),
			})
			defer stop()
			tour := &RouteTour{Handler: handler, Database: database}
			f.issue = tour.Issue(t)
			f.keys = tour.Keys.Load()
			stop()
			if t.Failed() {
				return fmt.Errorf("the test that built the task workflow fixture failed")
			}
			if pmdoc.ServedSchema() != f.schema {
				return fmt.Errorf("the block schema changed while filing the template issue")
			}
			var err error
			f.rows, err = taskFixtureRelations(ctx, database)
			return err
		},
	})
	f.check.Do(func() {
		var got []fixtureRelation
		got, f.err = taskFixtureRelations(t.Context(), database)
		if f.err == nil {
			f.err = compareFixtureRelations(f.rows, got)
			if f.err == nil {
				t.Logf("task workflow fixture copy: %d relations match the route fixture", len(got))
			}
		}
	})
	if f.err != nil {
		t.Fatalf("task workflow fixture copy: %v", f.err)
	}
	tour := newRouteTourOnStore(t, nil, nil, database)
	tour.Keys.Store(f.keys)
	return tour, f.issue
}

type fixtureRelation struct {
	name, kind, settings, values string
}

func taskFixtureRelations(ctx context.Context, database *store.Store) ([]fixtureRelation, error) {
	rows, err := database.Pool.Query(ctx, `
		select quote_ident(n.nspname) || '.' || quote_ident(c.relname), c.relkind::text,
		       coalesce((to_jsonb(s) - 'seqrelid')::text, '')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		left join pg_sequence s on s.seqrelid = c.oid
		where n.nspname not like 'pg\_%' escape '\' and n.nspname <> 'information_schema'
		  and c.relkind in ('r', 'm', 'S')
		order by n.nspname, c.relname`)
	if err != nil {
		return nil, err
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (fixtureRelation, error) {
		var item fixtureRelation
		err := row.Scan(&item.name, &item.kind, &item.settings)
		return item, err
	})
	if err != nil {
		return nil, err
	}
	if len(relations) == 0 {
		return nil, fmt.Errorf("the fixture database has no tables or sequences")
	}
	var batch pgx.Batch
	for i := range relations {
		item := &relations[i]
		if item.kind == "S" {
			batch.Queue("select jsonb_build_array(last_value, is_called)::text from " + item.name).
				QueryRow(func(row pgx.Row) error { return row.Scan(&item.values) })
			continue
		}
		batch.Queue(`select coalesce(string_agg(encode(value, 'hex'), ',' order by value), '')
			from (select record_send(held.*) as value from only ` + item.name + ` held) values_in_order`).
			QueryRow(func(row pgx.Row) error { return row.Scan(&item.values) })
	}
	if err := database.Pool.SendBatch(ctx, &batch).Close(); err != nil {
		return nil, err
	}
	return relations, nil
}

func compareFixtureRelations(want, got []fixtureRelation) error {
	if len(want) != len(got) {
		return fmt.Errorf("the route fixture has %d relations and the copy has %d", len(want), len(got))
	}
	for i := range want {
		if got[i] != want[i] {
			return fmt.Errorf("%s differs from the route fixture's %s", got[i].name, want[i].name)
		}
	}
	return nil
}
