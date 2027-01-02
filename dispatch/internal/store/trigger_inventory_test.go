package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
)

const keptUpkeep = "kept upkeep"
const keptRollback = "kept for a rollback"

type triggerListing struct {
	table, name, function, class string
}

func keptTriggers() []triggerListing {
	list := []triggerListing{
		{"issues", "issues_embeddings_enqueue", "embeddings_enqueue_issue", keptUpkeep},
		{"artifact_versions", "artifact_versions_issue_embeddings_enqueue", "embeddings_enqueue_issue_spec", keptUpkeep},
		{"issues", "search_coverage_issues_rows", "search_coverage_issues_refresh", keptUpkeep},
		{"artifacts", "search_coverage_artifacts_rows", "search_coverage_artifacts_refresh", keptUpkeep},
		{"artifact_versions", "search_coverage_artifact_versions_rows", "search_coverage_artifact_versions_refresh", keptUpkeep},
		{"search_coverage_issues", "search_coverage_issue_classes", "search_coverage_issue_classes", keptUpkeep},
		{"server_processes", "server_processes_search_upkeep_off", "search_upkeep_off", keptRollback},
	}
	add := func(table, name, function string) {
		list = append(list, triggerListing{table, name, function, keptUpkeep})
	}
	for _, table := range []string{"issues", "artifacts", "artifact_versions", "embeddings", "components", "check_results", "handoffs"} {
		add(table, "search_coverage_"+table+"_truncate", "search_coverage_truncated")
	}
	for _, event := range []string{"insert", "delete"} {
		for _, table := range []string{"artifact_versions", "components", "check_results", "handoffs"} {
			add(table, "search_coverage_"+table+"_"+event, "search_coverage_count_rows")
		}
	}
	for _, event := range []string{"insert", "update", "delete"} {
		add("embeddings", "search_coverage_embeddings_"+event, "search_coverage_count_embeddings")
	}
	return list
}

const dispatchTriggerQuery = `
select c.relname || '.' || t.tgname || ' -> ' ||
       case when p.pronamespace = 'public'::regnamespace then p.proname else p.oid::regprocedure::text end
from pg_trigger t
join pg_class c on c.oid = t.tgrelid
join pg_proc p on p.oid = t.tgfoid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal`

var droppedObjects = []string{
	"function embeddings_enqueue_issue()",
	"function embeddings_enqueue_issue_spec()",
	"function embeddings_enqueue(text, text, text)",
	"function embeddings_enqueue_window(text, text, text, text[])",
	"function search_coverage_issue_refresh(text)",
	"function search_coverage_issue_inputs(text, timestamp with time zone, text, xid)",
	"function search_coverage_issues_refresh()",
	"function search_coverage_artifacts_refresh()",
	"function search_coverage_artifact_versions_refresh()",
	"function search_coverage_count_rows()",
	"function search_coverage_count_embeddings()",
	"function search_coverage_truncated()",
	"function search_coverage_issue_classes()",
	"function search_upkeep_off()",
	"function search_coverage_issues_row_security_stamp()",
	"trigger search_coverage_issues.zz_row_security_stamp",
	"trigger search_coverage_issues.zz_row_security_stamp_unfilled",
	"function embedding_issue_sources_row_security_stamp()",
	"trigger embedding_issue_sources.zz_row_security_stamp",
	"trigger embedding_issue_sources.zz_row_security_stamp_unfilled",
	"relation search_coverage_counts",
	"relation search_coverage_deltas",
	"relation search_coverage_issues",
	"relation embedding_issue_sources",
	"column embeddings.next_attempt_at",
	"column embeddings.attempt_count",
	"column embeddings.confirmed_failures",
	"column embeddings.dead",
	"column embeddings.dead_model",
	"relation embeddings_pending",
	"relation embeddings_window_unembedded_since",
	"relation embeddings_window_embedded_since",
	"relation embeddings_dead_model",
}

const contractCatalog = `
with kept_tables(oid) as (
  select oid from pg_class where relnamespace = 'public'::regnamespace
    and relname in ('search_coverage_counts', 'search_coverage_deltas', 'search_coverage_issues', 'embedding_issue_sources')
)
select 'trigger ' || c.relname || '.' || t.tgname
from pg_trigger t join pg_class c on c.oid = t.tgrelid
where c.relnamespace = 'public'::regnamespace and not t.tgisinternal
union all
select 'function ' || proname || '(' || oidvectortypes(proargtypes) || ')'
from pg_proc where pronamespace = 'public'::regnamespace
union all
select 'relation ' || c.relname from pg_class c
where c.relnamespace = 'public'::regnamespace
  and not exists (select from pg_index i join kept_tables k on k.oid = i.indrelid where i.indexrelid = c.oid)
  and not exists (select from pg_depend d join kept_tables k on k.oid = d.refobjid
                  where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.deptype in ('a', 'i') and c.relkind = 'S')
union all
select 'column ' || c.relname || '.' || a.attname from pg_attribute a join pg_class c on c.oid = a.attrelid
where c.relnamespace = 'public'::regnamespace and c.relkind in ('r', 'p', 'v', 'm', 'f') and a.attnum > 0
  and not a.attisdropped and c.oid not in (select oid from kept_tables)
union all
select 'constraint ' || coalesce(c.relname || '.', '') || k.conname
from pg_constraint k left join pg_class c on c.oid = k.conrelid
where k.connamespace = 'public'::regnamespace and k.conrelid not in (select oid from kept_tables)
  -- PostgreSQL 18 exposes NOT NULL as a constraint. Like a default, it belongs to its column.
  and not exists (
    select from pg_attribute a where c.relname = 'embeddings' and k.contype = 'n'
      and a.attrelid = c.oid and k.conkey = array[a.attnum]
      and a.attname in ('next_attempt_at', 'attempt_count', 'confirmed_failures', 'dead', 'dead_model')
  )
union all
select 'type ' || typname from pg_type
where typnamespace = 'public'::regnamespace and typtype in ('d', 'e', 'r', 'm')`

func TestTheDropScriptIsSectionThreesList(t *testing.T) {
	t.Parallel()
	ctx, db := migratedTriggerSchema(t)
	before := catalogList(t, ctx, db, contractCatalog)
	applyTriggerDrop(t, ctx, db)
	after := catalogList(t, ctx, db, contractCatalog)
	want := slices.Clone(droppedObjects)
	for _, trigger := range keptTriggers() {
		want = append(want, "trigger "+trigger.table+"."+trigger.name)
	}
	compareCatalogLists(t, catalogDifference(before, after), want)
	compareCatalogLists(t, catalogDifference(after, before), nil)

	var tables []string
	for _, step := range retiredUpkeepSteps {
		tables = append(tables, retiredUpkeepTables(step)...)
	}
	var left []string
	if err := db.Pool.QueryRow(ctx, `select coalesce(array_agg(step), '{}') `+fromKeyFillStepsLeft, keyFillStepsOver(tables)).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("kepttriggers/drop.sql leaves the key fill of %q to run without its table", left)
	}
}

func TestTheUpkeepTriggersAreCaAfterCommitsList(t *testing.T) {
	t.Parallel()
	ctx, db := migratedTriggerSchema(t)
	const query = dispatchTriggerQuery + ` and p.prosrc ~* '\m(embeddings_enqueue|search_coverage_issue_refresh)\s*\(|\m(insert\s+into|update|delete\s+from|truncate(\s+table)?)\s+(public\.)?search_coverage_deltas\M'`
	var want []string
	for _, trigger := range keptTriggers() {
		if trigger.class == keptUpkeep {
			want = append(want, trigger.table+"."+trigger.name+" -> "+trigger.function)
		}
	}
	compareCatalogLists(t, catalogList(t, ctx, db, query), want)
	applyTriggerDrop(t, ctx, db)
	compareCatalogLists(t, catalogList(t, ctx, db, query), nil)
}

func migratedTriggerSchema(t *testing.T) (context.Context, *Store) {
	t.Helper()
	return t.Context(), openMigratedTestStore(t, latestVersion)
}

func applyTriggerDrop(t *testing.T, ctx context.Context, db *Store) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatalf("apply kepttriggers/drop.sql: %v", err)
	}
}

func catalogList(t *testing.T, ctx context.Context, db *Store, query string) []string {
	t.Helper()
	rows, err := db.Pool.Query(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	items, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return items
}

func catalogDifference(left, right []string) []string {
	present := make(map[string]bool, len(right))
	for _, item := range right {
		present[item] = true
	}
	var difference []string
	for _, item := range left {
		if !present[item] {
			difference = append(difference, item)
		}
	}
	slices.Sort(difference)
	return difference
}

func compareCatalogLists(t *testing.T, got, want []string) {
	t.Helper()
	if extra := catalogDifference(got, want); len(extra) != 0 {
		t.Errorf("unexpected catalog entries: %q", extra)
	}
	if missing := catalogDifference(want, got); len(missing) != 0 {
		t.Errorf("missing catalog entries: %q", missing)
	}
}
