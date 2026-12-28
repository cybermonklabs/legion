package api

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listCorpusDerived says how writeListCorpusOf writes the rows that the per-row triggers of
// issues, priority_tuples, embeddings and artifacts derive from the corpus's own rows.
type listCorpusDerived int

const (
	// listCorpusSetBased turns those triggers off (listCorpusPausedTriggers) while the corpus is
	// written, writes their rows in one statement each (listCorpusIssuesDerived,
	// recomputePriorityProjections, listCorpusArtifactsDerived) and turns them on again in the
	// transaction that writes the artifacts. seedListCorpus's template is written so.
	listCorpusSetBased listCorpusDerived = iota
	// listCorpusPerRow leaves every trigger on, as an application's write runs them: the write
	// that TestTheListCorpusWritesWhatItsTriggersWrite holds listCorpusSetBased's rows to.
	listCorpusPerRow
)

// listCorpusPausedTriggers are the triggers listCorpusSetBased turns off. The others stay on:
// issues_search and artifacts_ref_key set columns of the corpus's own rows, the statement trigger
// backlink_mark_artifacts_insert fires once, and delivery_rank_link_revision fires for each of the
// few blocked_by links.
var listCorpusPausedTriggers = []struct{ table, name string }{
	{"issues", "issue_folds_insert"},
	{"issues", "issues_embeddings_enqueue"},
	{"issues", "issues_issue_resolved_insert"},
	{"issues", "issues_issue_resolved_insert_exclusive"},
	{"issues", "issues_never_appended_insert"},
	{"issues", "issues_priority_members_insert"},
	{"issues", "issues_priority_members_insert_exclusive"},
	{"issues", "issues_search_items_queue"},
	{"issues", "issues_search_term_queue"},
	{"issues", "meaning_vectors_issue_insert"},
	{"issues", "search_coverage_issues_rows"},
	{"issues", "task_progress_owe_issues"},
	{"priority_tuples", "priority_tuples_priority_members"},
	{"priority_tuples", "priority_tuples_priority_members_exclusive"},
	{"embeddings", "search_coverage_embeddings_insert"},
	{"artifacts", "artifacts_question_revisions_inserted"},
	{"artifacts", "artifacts_scope_marks"},
	{"artifacts", "artifacts_search_items_queue"},
	{"artifacts", "meaning_vectors_artifact_insert"},
	{"artifacts", "search_coverage_artifacts_rows"},
}

// listCorpusPauseTriggers turns listCorpusPausedTriggers off and returns the statements that turn
// each on again as it was: enable, enable always (artifacts_scope_marks) or enable replica.
func listCorpusPauseTriggers(ctx context.Context, database *store.Store) ([]string, error) {
	restore := make([]string, 0, len(listCorpusPausedTriggers))
	for _, trigger := range listCorpusPausedTriggers {
		var enabled string
		if err := database.Pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgrelid = $1::regclass and tgname = $2`,
			trigger.table, trigger.name).Scan(&enabled); err != nil {
			return nil, fmt.Errorf("read whether %s on %s is on: %w", trigger.name, trigger.table, err)
		}
		state, on := map[string]string{"O": "enable", "A": "enable always", "R": "enable replica"}[enabled]
		if !on {
			return nil, fmt.Errorf("%s on %s is not on (tgenabled %q)", trigger.name, trigger.table, enabled)
		}
		if _, err := database.Pool.Exec(ctx, "alter table "+trigger.table+" disable trigger "+trigger.name); err != nil {
			return nil, fmt.Errorf("turn %s on %s off: %w", trigger.name, trigger.table, err)
		}
		restore = append(restore, "alter table "+trigger.table+" "+state+" trigger "+trigger.name)
	}
	return restore, nil
}

// listCorpusDerivedWrite is one statement that writes, for every row of the corpus at once, what
// the named paused triggers write for each, as their functions write it into tables that hold no
// row for the corpus's issues and documents yet. The _exclusive triggers set a setting of their
// transaction alone and write no row.
type listCorpusDerivedWrite struct{ triggers, statement string }

// listCorpusIssuesDerived writes, once the issues and tuples are in and before the issues' widths,
// the rows each issue's insert fires, in the order the issues were written (created_at), then the
// queue rows that each issue the widths' update (listCorpusWiden) changes fires.
var listCorpusIssuesDerived = []listCorpusDerivedWrite{
	{"issue_folds_insert (issue_folds_write)", `
		insert into issue_folds (key, project_key, key_folded, title_folded)
		select key, project_key, issue_fold(key), issue_fold(title) from issues order by created_at`},
	{"issues_never_appended_insert (issues_never_appended_write)", `
		insert into issues_never_appended (key) select key from issues where last_seq = 0 order by created_at`},
	{"issues_embeddings_enqueue (embeddings_enqueue_issue, embeddings_enqueue)", `
		insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
		select 'issue', i.key, e.text, encode(sha256(convert_to(e.text, 'UTF8')), 'hex'), embeddings_owner_project_key('issue', i.key)
		from issues i cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text) e
		order by i.created_at`},
	{"issues_search_items_queue (issues_search_items_queue)", `
		insert into search_items_queue (kind, item_id) select 'issue', key from issues order by created_at`},
	{"issues_search_term_queue (issues_search_term_queue)", `
		insert into search_term_queue (kind, issue_key, old_search) select 'issue', key, null from issues order by created_at`},
	{"meaning_vectors_issue_insert (meaning_vectors_queue_owner_if_source)", `
		insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'issue', i.key from issues i
		where exists (
			select 1 from embeddings e
			where e.kind = 'issue' and e.id = i.key and e.embedding is not null and e.model is not null)
		order by i.created_at`},
	{"task_progress_owe_issues (task_progress_owe)", `
		insert into task_progress_owed (issue_key)
		select i.key from issues i
		where i.tasks_version is distinct from coalesce((
				select v.number from artifact_versions v
				where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
				order by v.number desc limit 1), 0)
			or not exists (
				select 1 from issue_task_progress_rules r
				where r.issue_key = i.key and r.counted_version = i.tasks_version)
		order by i.created_at`},
	{"issues_search_items_queue and issues_search_term_queue on the widths' update", listCorpusWidths + `, widened as (
			select i.key, i.search from issues i
			join assigned a on a.key = i.key
			join vectors v on a.slot >= v.lo and a.slot < v.hi
		), items as (
			insert into search_items_queue (kind, item_id) select 'issue', key from widened
		)
		insert into search_term_queue (kind, issue_key, old_search)
		select 'issue', key, coalesce(search, ''::tsvector) from widened`},
}

// listCorpusArtifactsDerived writes, once the artifacts are in, the rows each artifact's insert
// fires, and the search coverage of each issue, which its insert, its embedding's and its spec's
// fire. comment_list_mark_document marks nothing for a document that no comment, ask or message
// reaches, so it runs for the others alone.
var listCorpusArtifactsDerived = []listCorpusDerivedWrite{
	{"artifacts_question_revisions_inserted (artifacts_question_revisions, question_owner_bump)", `
		insert into question_owner_revisions (issue_key, weight)
		select issue_key, 1 from artifacts where is_primary and issue_key is not null`},
	{"artifacts_search_items_queue (search_items_queue_by_id)", `
		insert into search_items_queue (kind, item_id) select 'document', id::text from artifacts`},
	{"meaning_vectors_artifact_insert (meaning_vectors_queue_owner_if_source)", `
		insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'document_block', a.id::text from artifacts a
		where exists (
			select 1 from embeddings e
			where e.kind = 'document_block' and split_part(e.id, '#', 1) = a.id::text
				and e.embedding is not null and e.model is not null)`},
	{"artifacts_scope_marks (comment_list_mark_document)", `
		select comment_list_mark_document(a.id, case when a.is_primary then a.issue_key end)
		from artifacts a
		where exists (
				select 1 from comments c
				where (c.anchor ->> 'artifact_id')::uuid = a.id or c.artifact_id = a.id
					or a.is_primary and c.issue_key = a.issue_key and c.reply_to is null)
			or exists (
				select 1 from asks k
				where coalesce(k.block_artifact_id, (k.anchor ->> 'artifact_id')::uuid) = a.id
					or k.artifact_id = a.id or a.is_primary and k.issue_key = a.issue_key)
			or exists (select 1 from messages m where a.is_primary and m.issue_key = a.issue_key)`},
	{"search_coverage_issues_rows, search_coverage_embeddings_insert and search_coverage_artifacts_rows (search_coverage_issue_refresh)", `
		insert into search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
		select c.key, c.has_text, c.matched, case when c.matched then coalesce(c.model, '') else '' end,
		       c.dead, c.waited_since, c.inputs
		from (
			select i.key, i.created_at,
			       (ascii(i.title) between 33 and 126
			        or issue_embedding_text(i.title, issue_embedding_spec(i.key)) ~ '[^[:space:]]') as has_text,
			       coalesce(e.embedding is not null and e.embedded_hash = case
			         when r.source = src.issue_source then e.content_hash
			         else encode(sha256(convert_to(issue_embedding_text(i.title, issue_embedding_spec(i.key)), 'UTF8')), 'hex')
			       end, false) as matched,
			       e.model,
			       coalesce(e.dead, false) as dead,
			       greatest(e.pending_since, i.created_at) as waited_since,
			       search_coverage_issue_inputs(src.issue_source, i.created_at, e.id, e.xmin) as inputs
			from issues i
			left join lateral (
				select v.id, v.xmin
				from artifact_versions v
				where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
				order by v.number desc
				limit 1
			) spec on true
			left join embeddings e on e.kind = 'issue' and e.id = i.key
			left join embedding_issue_sources r on r.key = i.key
			cross join lateral (
				select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':'
					|| coalesce(e.content_hash, '-') || ':' || i.title as issue_source
			) src
		) c
		order by c.created_at`},
}

func writeListCorpusDerived(ctx context.Context, tx pgx.Tx, writes []listCorpusDerivedWrite) error {
	for _, write := range writes {
		if _, err := tx.Exec(ctx, write.statement); err != nil {
			return fmt.Errorf("write what %s writes: %w", write.triggers, err)
		}
	}
	return nil
}

// listCorpusTriggersShape has the production corpus's shapes at about a twentieth of its counts:
// every priority holds issues of its own and inherited ones, under trees three levels deep whose
// parents and children sit in other projects, beside a retracted advance and advances of the gone
// priority. Its triggers fire row by row in seconds.
var listCorpusTriggersShape = listCorpusShape{
	issues: 840, advancing: 535, largest: 148, largestOpen: 64, largestOwn: 141, stated: 52, largestStated: 18,
	analyzedAfter: 100,
}

// listCorpusDerivedTables are tables the paused triggers write rows of the corpus into. The
// comparison must find rows in each, or it could pass without having read what they write.
var listCorpusDerivedTables = []string{
	"public.embeddings", "public.issue_folds", "public.issue_resolved", "public.issues_never_appended",
	"public.priority_members", "public.question_owner_revisions", "public.search_coverage_deltas",
	"public.search_coverage_issues", "public.search_items_queue", "public.search_term_queue",
	"public.task_progress_owed",
}

// TestTheListCorpusWritesWhatItsTriggersWrite holds listCorpusSetBased to the per-row triggers.
// It writes listCorpusTriggersShape twice, each on a database of its own: once with every trigger
// on (listCorpusPerRow), and once as seedListCorpus's template is written (listCorpusSetBased).
// Every row of every table must be the same in both, but for the values that no two writes share
// (listCorpusRowsRead), and every trigger must be as on or off in one as in the other.
func TestTheListCorpusWritesWhatItsTriggersWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	perRow, setBased := storetest.Open(t), storetest.Open(t)
	var since time.Time
	if err := perRow.Pool.QueryRow(ctx, `select now()`).Scan(&since); err != nil {
		t.Fatalf("read the time before the writes: %v", err)
	}
	start := since.UTC().Add(-30 * 24 * time.Hour).Truncate(time.Second)
	t.Run("writes", func(t *testing.T) {
		for _, write := range []struct {
			name     string
			database *store.Store
			derived  listCorpusDerived
		}{
			{"every trigger on", perRow, listCorpusPerRow},
			{"set based", setBased, listCorpusSetBased},
		} {
			t.Run(write.name, func(t *testing.T) {
				t.Parallel()
				var built listCorpus
				if err := writeListCorpusOf(t, write.database, listCorpusTriggersShape, start, write.derived, &built); err != nil {
					t.Fatalf("write the corpus with %s: %v", write.name, err)
				}
				t.Logf("%s: %s", write.name, built.String())
			})
		}
	})
	if t.Failed() {
		return
	}

	want, got := listCorpusRowsRead(t, perRow, since), listCorpusRowsRead(t, setBased, since)
	rows := 0
	for _, table := range listCorpusDerivedTables {
		if len(want[table]) == 0 {
			t.Errorf("the triggers wrote no row into %s, so the comparison cannot see what they write there", table)
		}
	}
	tables := maps.Clone(want)
	maps.Copy(tables, got)
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		rows += len(want[table])
		if onlyWant, onlyGot := listCorpusRowsApart(want[table], got[table]); len(onlyWant)+len(onlyGot) > 0 {
			t.Errorf("%s holds %d rows after the per-row write and %d after the set-based write; %d only after the per-row write, first %q; %d only after the set-based write, first %q",
				table, len(want[table]), len(got[table]), len(onlyWant), listCorpusFirstRows(onlyWant), len(onlyGot), listCorpusFirstRows(onlyGot))
		}
	}
	t.Logf("compared %d rows over %d tables", rows, len(want))

	wantTriggers, gotTriggers := listCorpusTriggerStates(t, perRow), listCorpusTriggerStates(t, setBased)
	if onlyWant, onlyGot := listCorpusRowsApart(wantTriggers, gotTriggers); len(onlyWant)+len(onlyGot) > 0 {
		t.Errorf("the triggers are not as on after the set-based write as after the per-row one: per-row %q, set-based %q", onlyWant, onlyGot)
	}
	t.Logf("compared the state of %d triggers", len(wantTriggers))
}

// listCorpusRowsRead reads every row of every table of database, by table, each row as text and
// the rows sorted. In place of a value no two writes share it reads a mark of what it is: a
// column a sequence or an identity numbers, a transaction id, a time at or after since (the time
// before the writes, so a time the write stamps), and in search_coverage_issues.inputs the
// transaction id of the issue's embedding row (search_coverage_issue_inputs).
func listCorpusRowsRead(t *testing.T, database *store.Store, since time.Time) map[string][]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname), a.attname, a.atttypid::regtype::text,
		       a.attidentity <> '' or coalesce(pg_get_expr(d.adbin, d.adrelid), '') like 'nextval(%'
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		left join pg_attrdef d on d.adrelid = c.oid and d.adnum = a.attnum
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg_toast%'
		order by 1, a.attnum`)
	if err != nil {
		t.Fatalf("read the tables' columns: %v", err)
	}
	type column struct {
		Table, Name, Type string
		Numbered          bool
	}
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[column])
	if err != nil {
		t.Fatalf("read the tables' columns: %v", err)
	}
	selects := map[string][]string{}
	for _, c := range columns {
		value := "t." + pgx.Identifier{c.Name}.Sanitize()
		switch {
		case c.Numbered:
			value = fmt.Sprintf("case when %s is not null then '(numbered)' end", value)
		case c.Type == "xid" || c.Type == "xid8":
			value = fmt.Sprintf("case when %s is not null then '(a transaction id)' end", value)
		case c.Type == "timestamp with time zone":
			value = fmt.Sprintf("case when %[1]s >= '%[2]s'::timestamptz then '(stamped by the write)' else %[1]s::text end",
				value, since.Format(time.RFC3339Nano))
		case c.Table == "public.search_coverage_issues" && c.Name == "inputs":
			value = `regexp_replace(t.inputs, '^([^:]*:[^:]*:)' || coalesce((select e.xmin::text from public.embeddings e
				where e.kind = 'issue' and e.id = t.key), '-') || ':', '\1(its embedding''s transaction id):')`
		}
		selects[c.Table] = append(selects[c.Table], value)
	}
	read := map[string][]string{}
	for table, values := range selects {
		texts, err := database.Pool.Query(ctx, fmt.Sprintf("select row(%s)::text from only %s t", strings.Join(values, ", "), table))
		if err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		lines, err := pgx.CollectRows(texts, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("read the rows of %s: %v", table, err)
		}
		if len(lines) > 0 {
			slices.Sort(lines)
			read[table] = lines
		}
	}
	return read
}

func listCorpusTriggerStates(t *testing.T, database *store.Store) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('%s %s %s', tgrelid::regclass, tgname, tgenabled) from pg_trigger where not tgisinternal order by 1`)
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	states, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the triggers: %v", err)
	}
	return states
}

// listCorpusRowsApart returns the rows of the sorted want and got that the other lacks, a row
// held twice counting twice.
func listCorpusRowsApart(want, got []string) (onlyWant, onlyGot []string) {
	for len(want) > 0 || len(got) > 0 {
		switch {
		case len(got) == 0 || len(want) > 0 && want[0] < got[0]:
			onlyWant, want = append(onlyWant, want[0]), want[1:]
		case len(want) == 0 || got[0] < want[0]:
			onlyGot, got = append(onlyGot, got[0]), got[1:]
		default:
			want, got = want[1:], got[1:]
		}
	}
	return onlyWant, onlyGot
}

func listCorpusFirstRows(rows []string) []string {
	first := rows[:min(len(rows), 2)]
	for index, row := range first {
		if len(row) > 400 {
			first[index] = row[:400] + "…"
		}
	}
	return first
}
