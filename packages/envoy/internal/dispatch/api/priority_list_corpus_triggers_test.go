package api

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// listCorpusDerived says how writeListCorpusOf writes the rows that the per-row triggers of
// issues, embeddings and artifacts derive from the corpus's own rows.
type listCorpusDerived int

const (
	// listCorpusSetBased stands listCorpusIssueTriggers down while each batch of issues is
	// copied, and listCorpusArtifactTriggers while the artifacts are written, and writes their
	// rows in the same transaction, in the order the rows are written
	// (listCorpusIssuesDerived, listCorpusArtifactsDerived). seedListCorpus's template is
	// written so.
	listCorpusSetBased listCorpusDerived = iota
	// listCorpusPerRow is main's write: every trigger fires but listCorpusProjectionTriggers. It
	// is the write TestTheListCorpusWritesWhatItsTriggersWrite holds listCorpusSetBased to.
	listCorpusPerRow
)

type listCorpusTrigger struct{ table, name string }

// listCorpusProjectionTriggers are the triggers both writes stand down while the issues and
// tuples are copied, as main does: recomputePriorityProjections writes their projections once.
var listCorpusProjectionTriggers = []listCorpusTrigger{
	{"issues", "issues_priority_members_insert"},
	{"issues", "issues_issue_resolved_insert"},
	{"priority_tuples", "priority_tuples_priority_members"},
}

// listCorpusIssueTriggers are the triggers of an issue's insert that listCorpusSetBased stands
// down. The others stay on: issues_search sets a column of the issue itself, the _exclusive
// triggers set a setting of the transaction, and the queue triggers (issues_search_items_queue,
// issues_search_term_queue) number their rows in the order the rows are written, which the
// queues' workers read.
var listCorpusIssueTriggers = []listCorpusTrigger{
	{"issues", "issue_folds_insert"},
	{"issues", "issues_embeddings_enqueue"},
	{"issues", "issues_never_appended_insert"},
	{"issues", "meaning_vectors_issue_insert"},
	{"issues", "search_coverage_issues_rows"},
	{"issues", "task_progress_owe_issues"},
	{"embeddings", "search_coverage_embeddings_insert"},
}

// listCorpusArtifactTriggers are the triggers of an artifact's insert that listCorpusSetBased
// stands down. artifacts_ref_key sets a column of the artifact itself, and
// artifacts_search_items_queue numbers its queue rows, so they stay on.
// search_coverage_artifacts_rows refreshes a coverage row that a spec with no version leaves as
// it was, and comment_list_mark_document marks nothing for a document no comment, ask or
// message reaches; the comparison holds both.
var listCorpusArtifactTriggers = []listCorpusTrigger{
	{"artifacts", "artifacts_question_revisions_inserted"},
	{"artifacts", "artifacts_scope_marks"},
	{"artifacts", "meaning_vectors_artifact_insert"},
	{"artifacts", "search_coverage_artifacts_rows"},
}

// listCorpusPauseTriggers turns triggers off and returns the statements that turn each on again
// as it was. It reads every trigger's state before it turns any off: a trigger must fire on this
// session as main's write runs it, so on (O) or always (A); off (D) or replica (R) is an error.
func listCorpusPauseTriggers(ctx context.Context, database *store.Store, triggers []listCorpusTrigger) ([]string, error) {
	restore := make([]string, 0, len(triggers))
	for _, trigger := range triggers {
		var enabled string
		if err := database.Pool.QueryRow(ctx, `select tgenabled::text from pg_trigger where tgrelid = $1::regclass and tgname = $2`,
			trigger.table, trigger.name).Scan(&enabled); err != nil {
			return nil, fmt.Errorf("read whether %s on %s is on: %w", trigger.name, trigger.table, err)
		}
		state, fires := map[string]string{"O": "enable", "A": "enable always"}[enabled]
		if !fires {
			return nil, fmt.Errorf("%s on %s does not fire on this session (tgenabled %q)", trigger.name, trigger.table, enabled)
		}
		restore = append(restore, "alter table "+trigger.table+" "+state+" trigger "+trigger.name)
	}
	for _, trigger := range triggers {
		if _, err := database.Pool.Exec(ctx, "alter table "+trigger.table+" disable trigger "+trigger.name); err != nil {
			return nil, fmt.Errorf("turn %s on %s off: %w", trigger.name, trigger.table, err)
		}
	}
	return restore, nil
}

// listCorpusDerivedWrite is one statement that writes what the named triggers write for the
// rows of one write, in the order those rows are written.
type listCorpusDerivedWrite struct{ triggers, statement string }

// listCorpusIssuesDerived writes, in the transaction that copies a batch of issues and after
// the copy, what each issue's insert fires, issue by issue in the order of the batch ($1, the
// batch's keys): each table takes its rows from one trigger, so its ids follow the batch's
// order. task_progress_owe_issues fires at the commit, after the others.
// search_coverage_issue_refresh runs as the embedding's insert runs it, once for each issue in
// order; the issue's own refresh that follows finds the row as it would leave it.
var listCorpusIssuesDerived = []listCorpusDerivedWrite{
	{"issue_folds_insert (issue_folds_write)", `
		insert into issue_folds (key, project_key, key_folded, title_folded)
		select i.key, i.project_key, issue_fold(i.key), issue_fold(i.title)
		from unnest($1::text[]) with ordinality b(key, n) join issues i on i.key = b.key
		order by b.n
		on conflict (key) do update
			set project_key = excluded.project_key, key_folded = excluded.key_folded, title_folded = excluded.title_folded`},
	{"issues_embeddings_enqueue (embeddings_enqueue_issue, embeddings_enqueue)", `
		with written as (
			insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
			select 'issue', i.key, e.text, encode(sha256(convert_to(e.text, 'UTF8')), 'hex'), embeddings_owner_project_key('issue', i.key)
			from unnest($1::text[]) with ordinality b(key, n) join issues i on i.key = b.key
			cross join lateral (select issue_embedding_text(i.title, issue_embedding_spec(i.key)) as text) e
			order by b.n
			on conflict (kind, id) do update
				set text_snapshot = excluded.text_snapshot, content_hash = excluded.content_hash,
				    project_key = excluded.project_key, attempt_count = 0, confirmed_failures = 0,
				    next_attempt_at = now(), dead = false, dead_model = null, pending_since = now()
				where embeddings.content_hash is distinct from excluded.content_hash
			returning 1
		)
		select pg_notify('dispatch_embeddings', '') where exists (select 1 from written)`},
	{"search_coverage_embeddings_insert and search_coverage_issues_rows (search_coverage_issue_refresh)", `
		select search_coverage_issue_refresh(b.key)
		from (select key, n from unnest($1::text[]) with ordinality b(key, n) order by n) b`},
	{"issues_never_appended_insert (issues_never_appended_write)", `
		insert into issues_never_appended (key)
		select i.key from unnest($1::text[]) with ordinality b(key, n) join issues i on i.key = b.key
		where i.last_seq = 0
		order by b.n
		on conflict (key) do nothing`},
	{"meaning_vectors_issue_insert (meaning_vectors_queue_owner_if_source)", `
		insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'issue', b.key from unnest($1::text[]) with ordinality b(key, n)
		where exists (
			select 1 from embeddings e
			where e.kind = 'issue' and e.id = b.key and e.embedding is not null and e.model is not null)
		order by b.n`},
	{"task_progress_owe_issues (task_progress_owe)", `
		with owed as (
			insert into task_progress_owed (issue_key)
			select i.key from unnest($1::text[]) with ordinality b(key, n) join issues i on i.key = b.key
			where i.tasks_version is distinct from coalesce((
					select v.number from artifact_versions v
					where v.artifact_id = (select a.id from artifacts a where a.issue_key = i.key and a.is_primary)
					order by v.number desc limit 1), 0)
				or not exists (
					select 1 from issue_task_progress_rules r
					where r.issue_key = i.key and r.counted_version = i.tasks_version)
			order by b.n
			returning 1
		)
		select pg_notify('dispatch_task_progress_owed', '') where exists (select 1 from owed)`},
}

// listCorpusArtifactsDerived writes, in the transaction that writes the artifacts and after
// them, what each artifact's insert fires, in the order the artifacts were written (ctid: the
// table held none before).
var listCorpusArtifactsDerived = []listCorpusDerivedWrite{
	{"artifacts_question_revisions_inserted (artifacts_question_revisions, question_owner_bump)", `
		insert into question_owner_revisions (issue_key, weight)
		select issue_key, 1 from artifacts where is_primary and issue_key is not null order by ctid`},
	{"meaning_vectors_artifact_insert (meaning_vectors_queue_owner_if_source)", `
		insert into meaning_vectors_owner_repairs (kind, owner_id)
		select 'document_block', a.id::text from artifacts a
		where exists (
			select 1 from embeddings e
			where e.kind = 'document_block' and split_part(e.id, '#', 1) = a.id::text
				and e.embedding is not null and e.model is not null)
		order by a.ctid`},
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
}

// writeListCorpusDerived runs writes in tx, each with keys as $1 where keys is not nil.
func writeListCorpusDerived(ctx context.Context, tx pgx.Tx, writes []listCorpusDerivedWrite, keys []string) error {
	for _, write := range writes {
		var arguments []any
		if keys != nil {
			arguments = append(arguments, keys)
		}
		if _, err := tx.Exec(ctx, write.statement, arguments...); err != nil {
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

// listCorpusDerivedTables are tables the paused triggers, and the triggers that stay on, write
// rows of the corpus into, and the sequences. The comparison must find rows in each, or it could
// pass without having read what they write.
var listCorpusDerivedTables = []string{
	"(sequences)", "public.embeddings", "public.issue_folds", "public.issue_resolved", "public.issues_never_appended",
	"public.priority_members", "public.question_owner_revisions", "public.search_coverage_deltas",
	"public.search_coverage_issues", "public.search_items_queue", "public.search_term_queue",
	"public.task_progress_owed",
}

// TestTheListCorpusWritesWhatItsTriggersWrite holds listCorpusSetBased to main's write. It writes
// listCorpusTriggersShape twice, each on a database cloned from the same template: once as main
// writes it (listCorpusPerRow), and once as seedListCorpus's template is written
// (listCorpusSetBased). Every row of every table must be the same in both, ids and sequences
// included, and each row in the same transaction, with the same write times, counted by their
// order (listCorpusRowsRead). Every trigger must be as on or off in one as in the other.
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
			t.Errorf("%s holds %d rows after main's write and %d after the set-based write; %d only after main's, first %q; %d only after the set-based write, first %q",
				table, len(want[table]), len(got[table]), len(onlyWant), listCorpusFirstRows(onlyWant), len(onlyGot), listCorpusFirstRows(onlyGot))
		}
	}
	t.Logf("compared %d rows over %d tables", rows, len(want))

	wantTriggers, gotTriggers := listCorpusTriggerStates(t, perRow), listCorpusTriggerStates(t, setBased)
	if onlyWant, onlyGot := listCorpusRowsApart(wantTriggers, gotTriggers); len(onlyWant)+len(onlyGot) > 0 {
		t.Errorf("the triggers are not as on after the set-based write as after main's: main's %q, set-based %q", onlyWant, onlyGot)
	}
	t.Logf("compared the state of %d triggers", len(wantTriggers))
}

// listCorpusMark is a value listCorpusRowsRead reads by its order among the database's values
// of its kind: x a transaction id, t a time at or after the writes began.
var listCorpusMark = regexp.MustCompile(`⟨([xt]):(-?[0-9]+)⟩`)

// listCorpusRowsRead reads every row of every table of database, by table, each row as text and
// the rows sorted, and the last value of each sequence as table "(sequences)". Each row begins
// with the transaction that wrote it (xmin). A transaction id, in a column or in
// search_coverage_issues.inputs (search_coverage_issue_inputs), reads as its place among the
// database's transaction ids, and a time at or after since as its place among those times: two
// writes from one template that write the same rows in the same transactions at the same moments
// of them read the same, and a row moved to another transaction, or a time moved, does not.
func listCorpusRowsRead(t *testing.T, database *store.Store, since time.Time) map[string][]string {
	t.Helper()
	ctx := context.Background()
	rows, err := database.Pool.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname), a.attname, a.atttypid::regtype::text
		from pg_class c
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
		where c.relkind = 'r' and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg_toast%'
		order by 1, a.attnum`)
	if err != nil {
		t.Fatalf("read the tables' columns: %v", err)
	}
	type column struct{ Table, Name, Type string }
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[column])
	if err != nil {
		t.Fatalf("read the tables' columns: %v", err)
	}
	selects := map[string][]string{}
	for _, c := range columns {
		if selects[c.Table] == nil {
			selects[c.Table] = []string{`'⟨x:' || t.xmin::text || '⟩'`}
		}
		value := "t." + pgx.Identifier{c.Name}.Sanitize()
		switch {
		case c.Type == "xid" || c.Type == "xid8":
			value = fmt.Sprintf(`'⟨x:' || (%s::text::numeric %% 4294967296)::text || '⟩'`, value)
		case c.Type == "timestamp with time zone":
			value = fmt.Sprintf(`case when isfinite(%[1]s) and %[1]s >= '%[2]s'::timestamptz
				then '⟨t:' || (extract(epoch from %[1]s) * 1000000)::bigint::text || '⟩' else %[1]s::text end`,
				value, since.Format(time.RFC3339Nano))
		case c.Table == "public.search_coverage_issues" && c.Name == "inputs":
			value = `regexp_replace(t.inputs, '^([^:]*:[^:]*:)([0-9]+):', '\1⟨x:\2⟩:')`
		}
		selects[c.Table] = append(selects[c.Table], value)
	}
	// Every table in one statement for each database, not one statement for each table.
	branches := []string{`select '(sequences)', format('%I.%I %s', schemaname, sequencename, coalesce(last_value::text, 'never called')) from pg_sequences`}
	for _, table := range slices.Sorted(maps.Keys(selects)) {
		branches = append(branches, fmt.Sprintf("select '%s', row(%s)::text from only %s t",
			strings.ReplaceAll(table, "'", "''"), strings.Join(selects[table], ", "), table))
	}
	texts, err := database.Pool.Query(ctx, strings.Join(branches, "\nunion all\n"))
	if err != nil {
		t.Fatalf("read the rows of every table: %v", err)
	}
	type tableRow struct{ Table, Row string }
	lines, err := pgx.CollectRows(texts, pgx.RowToStructByPos[tableRow])
	if err != nil {
		t.Fatalf("read the rows of every table: %v", err)
	}
	read := map[string][]string{}
	for _, line := range lines {
		read[line.Table] = append(read[line.Table], line.Row)
	}
	listCorpusPlaceMarks(read)
	return read
}

// listCorpusPlaceMarks replaces each listCorpusMark in read by the place of its value among the
// values of its kind in read, and sorts each table's rows.
func listCorpusPlaceMarks(read map[string][]string) {
	values := map[string]map[int64]bool{"x": {}, "t": {}}
	for _, rows := range read {
		for _, row := range rows {
			for _, mark := range listCorpusMark.FindAllStringSubmatch(row, -1) {
				value, _ := strconv.ParseInt(mark[2], 10, 64)
				values[mark[1]][value] = true
			}
		}
	}
	places := map[string]map[int64]int{}
	for kind, seen := range values {
		places[kind] = map[int64]int{}
		for place, value := range slices.Sorted(maps.Keys(seen)) {
			places[kind][value] = place + 1
		}
	}
	names := map[string]string{"x": "transaction", "t": "time"}
	for _, rows := range read {
		for index, row := range rows {
			rows[index] = listCorpusMark.ReplaceAllStringFunc(row, func(text string) string {
				mark := listCorpusMark.FindStringSubmatch(text)
				value, _ := strconv.ParseInt(mark[2], 10, 64)
				return fmt.Sprintf("⟨%s %d⟩", names[mark[1]], places[mark[1]][value])
			})
		}
		slices.Sort(rows)
	}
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
