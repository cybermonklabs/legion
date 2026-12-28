package api

import (
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	punctuatedPriority = "ci-fixes"
	letteredPriority   = "cicd"
	originPriority     = "docs"
)

func collatePriorityIDsAsADeploymentDoes(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	var icu bool
	if err := database.Pool.QueryRow(ctx, `select count(*) > 0 from pg_collation where collprovider = 'i'`).Scan(&icu); err != nil {
		t.Fatalf("ask whether this Postgres was built with ICU: %v", err)
	}
	if !icu {
		t.Skip("a PostgreSQL built with ICU must serve this test: ICU is what holds the priority ids under one known collation weighing punctuation last, an order the Go merge of the advances lists does not follow")
	}
	for _, statement := range []string{
		`create collation punctuation_last (provider = icu, locale = 'en-US-u-ka-shifted')`,
		// A trigger that names the column in its definition refuses the change. A deployment of that collation has the same
		// triggers, so each is made again as it was.
		`do $$
		declare
			made text[];
			held record;
			definition text;
		begin
			for held in select tgname, pg_get_triggerdef(oid) as definition from pg_trigger
				where tgrelid = 'public.priority_tuples'::regclass and not tgisinternal order by tgname
			loop
				made := made || held.definition;
				execute format('drop trigger %I on public.priority_tuples', held.tgname);
			end loop;
			alter table public.priority_tuples alter column to_id type text collate punctuation_last;
			foreach definition in array made loop
				execute definition;
			end loop;
		end $$`,
		`alter table priority_nodes alter column id type text collate punctuation_last`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("hold the priority ids under a deployment's own collation (%s): %v", statement, err)
		}
	}
	var lettersFirst bool
	if err := database.Pool.QueryRow(ctx, `select $1::text collate punctuation_last < $2::text collate punctuation_last`,
		letteredPriority, punctuatedPriority).Scan(&lettersFirst); err != nil {
		t.Fatalf("compare the two ids under the collation: %v", err)
	}
	if !lettersFirst {
		t.Fatalf("punctuation_last does not sort %q before %q, so it is not the order the defect turns on", letteredPriority, punctuatedPriority)
	}
}

func TestAdvancesListEachPriorityOnceHoweverTheDatabaseCollatesTheIDs(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	collatePriorityIDsAsADeploymentDoes(t, database)
	createTestProject(t, handler, "COLL")
	for _, id := range []string{punctuatedPriority, letteredPriority, originPriority} {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	parent := seedPriorityIssue(t, handler, "COLL", "The parent stating both", "", "",
		[]string{punctuatedPriority, letteredPriority})
	child := seedPriorityIssue(t, handler, "COLL", "The child stating two", "backlog", parent,
		[]string{punctuatedPriority, originPriority})

	want := map[string][]string{
		parent: {punctuatedPriority + " own", letteredPriority + " own"},
		child:  {punctuatedPriority + " own", letteredPriority + " inherited", originPriority + " own"},
	}
	for key, entries := range want {
		if got := advanceEntries(readTestIssue(t, handler, key).Advances); !slices.Equal(got, entries) {
			t.Errorf("the read of %s says it advances %v, want %v", key, got, entries)
		}
	}
	for _, target := range []string{
		"/api/v1/issues?advances=any",
		"/api/v1/issues?advances=" + punctuatedPriority,
		"/api/v1/issues?advances=" + letteredPriority,
	} {
		for key, entries := range want {
			if got := advanceEntries(listedIssue(t, handler, target, key).Advances); !slices.Equal(got, entries) {
				t.Errorf("%s says %s advances %v, want %v", target, key, got, entries)
			}
		}
	}
	body := readPriorities(t, handler, "")
	if got, entries := advanceEntries(backlogRow(t, body, child).Advances), want[child]; !slices.Equal(got, entries) {
		t.Errorf("the backlog-or-icebox list says %s advances %v, want %v", child, got, entries)
	}
}
