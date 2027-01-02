package embedqueue

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/embed"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/refs/refsindex"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/kepttriggers"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type countingTrigger struct {
	table, name string
	row         bool
	events      []string
	columns     []string
}

func (trigger countingTrigger) String() string {
	level := "statement"
	if trigger.row {
		level = "row"
	}
	events := strings.Join(trigger.events, " or ")
	if len(trigger.columns) > 0 {
		events += " (update of " + strings.Join(trigger.columns, ", ") + ")"
	}
	return fmt.Sprintf("%s on %s: after %s, for each %s", trigger.name, trigger.table, events, level)
}

var countingTriggers = []countingTrigger{
	{"embeddings", "search_coverage_embeddings_insert", false, []string{"insert"}, nil},
	{"embeddings", "search_coverage_embeddings_update", false, []string{"update"}, nil},
	{"embeddings", "search_coverage_embeddings_delete", false, []string{"delete"}, nil},
	{"embeddings", "search_coverage_embeddings_truncate", false, []string{"truncate"}, nil},
	{"components", "search_coverage_components_insert", false, []string{"insert"}, nil},
	{"components", "search_coverage_components_delete", false, []string{"delete"}, nil},
	{"components", "search_coverage_components_truncate", false, []string{"truncate"}, nil},
	{"artifact_versions", "search_coverage_artifact_versions_insert", false, []string{"insert"}, nil},
	{"artifact_versions", "search_coverage_artifact_versions_delete", false, []string{"delete"}, nil},
	{"artifact_versions", "search_coverage_artifact_versions_rows", true, []string{"insert", "update", "delete"}, []string{"markdown"}},
	{"artifact_versions", "search_coverage_artifact_versions_truncate", false, []string{"truncate"}, nil},
	{"check_results", "search_coverage_check_results_insert", false, []string{"insert"}, nil},
	{"check_results", "search_coverage_check_results_delete", false, []string{"delete"}, nil},
	{"check_results", "search_coverage_check_results_truncate", false, []string{"truncate"}, nil},
	{"handoffs", "search_coverage_handoffs_insert", false, []string{"insert"}, nil},
	{"handoffs", "search_coverage_handoffs_delete", false, []string{"delete"}, nil},
	{"handoffs", "search_coverage_handoffs_truncate", false, []string{"truncate"}, nil},
	{"issues", "search_coverage_issues_rows", true, []string{"insert", "update", "delete"}, []string{"created_at", "title"}},
	{"issues", "search_coverage_issues_truncate", false, []string{"truncate"}, nil},
	{"artifacts", "search_coverage_artifacts_rows", true, []string{"insert", "update", "delete"}, []string{"is_primary", "issue_key"}},
	{"artifacts", "search_coverage_artifacts_truncate", false, []string{"truncate"}, nil},
	{"search_coverage_issues", "search_coverage_issue_classes", true, []string{"insert", "update", "delete"}, nil},
}

const (
	triggerTypeRow      = 1 << 0
	triggerTypeBefore   = 1 << 1
	triggerTypeInsert   = 1 << 2
	triggerTypeDelete   = 1 << 3
	triggerTypeUpdate   = 1 << 4
	triggerTypeTruncate = 1 << 5
	triggerTypeInstead  = 1 << 6
)

type installedCountingTrigger struct {
	countingTrigger
	timing  string
	enabled string
}

func installedCountingTriggers(t *testing.T, database *store.Store) map[string]installedCountingTrigger {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.relname::text, t.tgname::text, t.tgtype::int, t.tgenabled::text,
		       array(select a.attname::text from pg_attribute a
		              where a.attrelid = t.tgrelid and a.attnum = any(t.tgattr::int2[])
		              order by a.attname)
		  from pg_trigger t join pg_class c on c.oid = t.tgrelid
		 where not t.tgisinternal and t.tgname like 'search\_coverage\_%'`)
	if err != nil {
		t.Fatalf("read the counting triggers: %v", err)
	}
	installed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (installedCountingTrigger, error) {
		var trigger installedCountingTrigger
		var tgtype int
		if err := row.Scan(&trigger.table, &trigger.name, &tgtype, &trigger.enabled, &trigger.columns); err != nil {
			return trigger, err
		}
		trigger.row = tgtype&triggerTypeRow != 0
		switch {
		case tgtype&triggerTypeInstead != 0:
			trigger.timing = "instead of"
		case tgtype&triggerTypeBefore != 0:
			trigger.timing = "before"
		default:
			trigger.timing = "after"
		}
		for _, event := range []struct {
			bit  int
			name string
		}{{triggerTypeInsert, "insert"}, {triggerTypeUpdate, "update"}, {triggerTypeDelete, "delete"}, {triggerTypeTruncate, "truncate"}} {
			if tgtype&event.bit != 0 {
				trigger.events = append(trigger.events, event.name)
			}
		}
		if len(trigger.columns) == 0 {
			trigger.columns = nil
		}
		return trigger, nil
	})
	if err != nil {
		t.Fatalf("scan the counting triggers: %v", err)
	}
	byName := map[string]installedCountingTrigger{}
	for _, trigger := range installed {
		byName[trigger.table+"."+trigger.name] = trigger
	}
	return byName
}

func countingTriggersDiffer(installed map[string]installedCountingTrigger) []string {
	var differences []string
	listed := map[string]bool{}
	for _, want := range countingTriggers {
		key := want.table + "." + want.name
		listed[key] = true
		got, found := installed[key]
		switch {
		case !found:
			differences = append(differences, "missing: "+want.String())
		case got.timing != "after" || got.row != want.row || !slices.Equal(got.events, want.events) || !slices.Equal(got.columns, want.columns):
			differences = append(differences, fmt.Sprintf("%s is %s (%s), want %s", key, got.countingTrigger, got.timing, want))
		case got.enabled != "O":
			differences = append(differences, fmt.Sprintf("%s has tgenabled %q, want 'O': it must fire in the ordinary mode", key, got.enabled))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(installed)) {
		if !listed[key] {
			differences = append(differences, "not in countingTriggers: "+installed[key].countingTrigger.String())
		}
	}
	return differences
}

func TestEveryCountedTableCarriesItsCountingTrigger(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if differences := countingTriggersDiffer(installedCountingTriggers(t, database)); len(differences) > 0 {
		t.Fatalf("on a fresh database the counting triggers differ from the %d listed:\n%s",
			len(countingTriggers), strings.Join(differences, "\n"))
	}

	var tables []string
	for _, trigger := range countingTriggers {
		if !slices.Contains(tables, trigger.table) {
			tables = append(tables, trigger.table)
		}
	}
	for _, table := range tables {
		withTableTriggersOff(t, database, table, func(querier) {})
	}
	if differences := countingTriggersDiffer(installedCountingTriggers(t, database)); len(differences) > 0 {
		t.Fatalf("after withTableTriggersOff on %s the counting triggers differ from the %d listed:\n%s",
			strings.Join(tables, ", "), len(countingTriggers), strings.Join(differences, "\n"))
	}
}

type coverageForm struct {
	name          string
	open          func(*testing.T) *store.Store
	requireAnswer func(t *testing.T, database *store.Store, stage string)
}

var coverageForms = []coverageForm{
	{"before the switch", func(t *testing.T) *store.Store { return storetest.Open(t) },
		func(t *testing.T, database *store.Store, stage string) { requireMainsAnswer(t, database, stage) }},
	{"after the removal", openHeadCoverage, requireHeadAnswer},
}

func TestTwoWritesToOneIssuesInputsCountItAtTheTextBothLeave(t *testing.T) {
	t.Parallel()
	for _, form := range coverageForms {
		t.Run(form.name, func(t *testing.T) {
			t.Parallel()
			twoWritesToOneIssuesInputsCountItAtTheTextBothLeave(t, form)
		})
	}
}

func twoWritesToOneIssuesInputsCountItAtTheTextBothLeave(t *testing.T, form coverageForm) {
	t.Helper()
	database := form.open(t)
	ctx := t.Context()
	const key, title, spec = "TWO-1", "The title A writes", "## Summary\n\nThe spec B writes."
	seedIssue(t, database, "TWO", key, " ")
	document := seedSpec(t, database.Pool, "TWO", key, "\t")
	saveIssueVectorAt(t, database.Pool, key, title, spec)
	form.requireAnswer(t, database, "before the writes")

	a, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin A: %v", err)
	}
	defer func() { _ = a.Rollback(ctx) }()
	b, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin B: %v", err)
	}
	defer func() { _ = b.Rollback(ctx) }()
	var bPID uint32
	if err := b.QueryRow(ctx, `select pg_backend_pid()`).Scan(&bPID); err != nil {
		t.Fatalf("read B's backend: %v", err)
	}
	mustExec(t, a, `update issues set title = $2 where key = $1`, key, title)
	rewritten := make(chan error, 1)
	go func() {
		_, err := b.Exec(ctx, `update artifact_versions set markdown = $2 where artifact_id = $1`, document, spec)
		rewritten <- err
	}()
	if err, early := storetest.WaitForQueuedBehind(t, a, bPID, rewritten); early {
		t.Fatalf("B's rewrite of the spec ended (%v) before A committed: it never waited on A", err)
	}
	if err := a.Commit(ctx); err != nil {
		t.Fatalf("commit A: %v", err)
	}
	if err := testwait.Receive(t, "B's rewrite of the spec to end once A committed", rewritten); err != nil {
		t.Fatalf("B's rewrite of the spec: %v", err)
	}
	if err := b.Commit(ctx); err != nil {
		t.Fatalf("commit B: %v", err)
	}

	requireCurrent := func(stage string) {
		t.Helper()
		want := model.SearchCoverageCounts{Items: 1, Current: 1}
		if got := readHeadCoverage(t, database, configuredIdentity).Kinds.Issue; got != want {
			t.Errorf("%s the issue counts are %+v, want %+v: its vector holds the text both writes leave", stage, got, want)
		}
	}
	requireCurrent("after A and B committed")
	form.requireAnswer(t, database, "after A and B committed")
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	requireCurrent("once the worker applied both writes")
	requireHeadAnswer(t, database, "once the worker applied both writes")
}

var countedTables = []string{"embedding_queue", "embeddings", "issues", "artifacts", "artifact_versions", "components", "check_results", "handoffs"}

const writeTally = `
	select coalesce(sum(n_tup_ins + n_tup_upd + n_tup_del) filter (where relname = any($1::text[])), 0)::bigint,
	       coalesce(sum(n_tup_ins) filter (where relname = 'search_upkeep_marks'), 0)::bigint
	from pg_stat_xact_user_tables where schemaname = 'public'`

func requireMarksBounded(t *testing.T, write string, marks, changed int64) {
	t.Helper()
	if marks > 2*changed {
		t.Errorf("%s inserted %d marks for %d changed rows, more than twice as many", write, marks, changed)
	}
}

func requireWriteKept(t *testing.T, database *store.Store, write string, run func(tx pgx.Tx) (uncounted int64)) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("%s: begin its transaction: %v", write, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	tally := func() (changed, marks int64) {
		t.Helper()
		if err := tx.QueryRow(ctx, writeTally, countedTables).Scan(&changed, &marks); err != nil {
			t.Fatalf("%s: read what it wrote: %v", write, err)
		}
		return changed, marks
	}
	changedBefore, marksBefore := tally()
	uncounted := run(tx)
	changed, marks := tally()
	changed, marks = changed-changedBefore, marks-marksBefore
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("%s: commit: %v", write, err)
	}
	requireMarksBounded(t, write, marks, changed+uncounted)
	requireHeadAnswer(t, database, "after "+write)
	return marks
}

// documentOf is a document's markdown made of blocks, each (id, type, text), one blank line apart,
// and the blocks with their places in it, as the version write's parser reports them.
func documentOf(blocks ...[3]string) (string, []pmdoc.BlockOffset) {
	var markdown strings.Builder
	parsed := make([]pmdoc.BlockOffset, 0, len(blocks))
	for _, block := range blocks {
		if markdown.Len() > 0 {
			markdown.WriteString("\n\n")
		}
		from := markdown.Len()
		markdown.WriteString(block[2])
		parsed = append(parsed, pmdoc.BlockOffset{ID: block[0], Type: block[1], From: from, To: markdown.Len()})
	}
	return markdown.String(), parsed
}

func TestEveryWriteKeepsTheCounts(t *testing.T) {
	t.Parallel()
	for _, dropped := range []bool{false, true} {
		for _, running := range []bool{false, true} {
			t.Run(fmt.Sprintf("dropped=%t/worker=%t", dropped, running), func(t *testing.T) {
				testEveryWriteKeepsTheCounts(t, dropped, running)
			})
		}
	}
}

func testEveryWriteKeepsTheCounts(t *testing.T, dropped, running bool) {
	database := storetest.Open(t)
	ctx := context.Background()
	q := database.Pool
	states := seedEveryCoverageState(t, database)
	const project = "EVRY"
	for _, issue := range [][2]string{
		{"EVRY-2", "An issue a primary document moves to"},
		{"EVRY-3", "An issue whose delete cascades to its result and its handoff"},
		{"EVRY-4", "An issue whose result its document's delete cascades to"},
		{"EVRY-BLANK", " "},
	} {
		seedIssue(t, database, project, issue[0], issue[1])
	}
	updateRow(t, q, "issue", "EVRY-BLANK", `dead = true, confirmed_failures = 10, attempt_count = 12, dead_model = $3`, configuredIdentity)
	projectDocument := func(slug string) string {
		t.Helper()
		var id string
		if err := q.QueryRow(ctx, `
			insert into artifacts (project_key, slug, name, kind, created_by, ref_key)
			values ($1, $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}', $1 || '/' || $2)
			returning id::text`, project, slug).Scan(&id); err != nil {
			t.Fatalf("seed the project document %s: %v", slug, err)
		}
		return id
	}
	notes, checked := projectDocument("notes"), projectDocument("checked")
	var other string
	if err := q.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('EVRY-2', $1, 'other', 'other.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text`, project).Scan(&other); err != nil {
		t.Fatalf("seed EVRY-2's other document: %v", err)
	}
	insertCheckResult(t, q, "EVRY-4", checked)
	seedComponentsArchitecture(t, q, project, 906)
	insertComponent(t, q, project, "old-a", 906)
	insertComponent(t, q, project, "old-b", 906)
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A title restored with its trigger off' where key = $1`, states.titleRestored)
	})
	enqueueLegacyFixtures(t, database)
	mustExec(t, q, `insert into embeddings (kind,id,text_snapshot,content_hash)
		values ('comment','every-write-comment','A whole-text row the block index retires','legacy')`)
	wake := make(chan struct{}, 1)
	start := headCoverageWorker(t, database, wake)
	stop := start()
	waitForHeadCoverage(t, database)
	if dropped {
		stop()
		mustExec(t, q, kepttriggers.DropSQL)
		if running {
			stop = start()
		}
	}
	if !running {
		stop()
	}
	requireHeadAnswer(t, database, "after activation")

	checkWrite := func(name string, run func(pgx.Tx) int64) int64 {
		marks := requireWriteKept(t, database, name, run)
		if running {
			select {
			case wake <- struct{}{}:
			default:
			}
			waitForHeadCoverage(t, database)
		}
		return marks
	}

	checkWrite("an issue's insert", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('EVRY-1', $1, 100, 'An issue every write keeps', '{"kind":"user","id":"alice"}', 'A')`, project)
		return 0
	})
	checkWrite("an issue's row embedded at its text, as commitEmbeddings commits it", func(tx pgx.Tx) int64 {
		saveHeadIssueVector(t, tx, "EVRY-1", configuredIdentity)
		return 0
	})
	checkWrite("a title edit", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update issues set title = 'An issue every write keeps, edited' where key = 'EVRY-1'`)
		return 0
	})
	checkWrite("a created_at change", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update issues set created_at = now() - interval '2 hours' where key = 'EVRY-1'`)
		return 0
	})

	var spec string
	checkWrite("a primary document's insert", func(tx pgx.Tx) int64 {
		if err := tx.QueryRow(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ('EVRY-1', $1, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id::text`, project).Scan(&spec); err != nil {
			t.Fatalf("insert EVRY-1's primary document: %v", err)
		}
		return 0
	})
	checkWrite("a new primary version", func(tx pgx.Tx) int64 {
		addVersion(t, tx, spec, 1, "## Summary\n\nThe spec every write keeps.\n")
		return 0
	})
	checkWrite("a primary version's markdown changed in place", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update artifact_versions set markdown = '## Summary\n\nThe spec, changed in place.\n' where artifact_id = $1 and number = 1`, spec)
		return 0
	})
	checkWrite("a version of a document that is not primary", func(tx pgx.Tx) int64 {
		addVersion(t, tx, other, 1, "Notes on EVRY-2, which are not its spec.")
		return 0
	})
	checkWrite("an update of is_primary", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update artifacts set is_primary = false where id = $1`, spec)
		return 0
	})
	checkWrite("an update of issue_key", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update artifacts set issue_key = 'EVRY-2', is_primary = true where id = $1`, spec)
		return 0
	})
	checkWrite("a primary document's removal, its versions first, in the statements a build before the deleted mark removes a document with", func(tx pgx.Tx) int64 {
		for _, table := range []string{"artifact_versions", "doc_updates", "doc_snapshots", "doc_checkpoints", "document_search",
			"doc_compaction_owed", "search_term_queue", "user_threads"} {
			mustExec(t, tx, `delete from `+table+` where artifact_id = $1`, spec)
		}
		mustExec(t, tx, `delete from artifacts where id = $1`, spec)
		return 0
	})

	twoSections, twoSectionsBlocks := documentOf(
		[3]string{"h1", "heading", "# Survey"}, [3]string{"p1", "paragraph", "The first section's paragraph."},
		[3]string{"h2", "heading", "# Findings"}, [3]string{"p2", "paragraph", "The second section's paragraph."})
	rewritten, rewrittenBlocks := documentOf(
		[3]string{"h1", "heading", "# Survey"}, [3]string{"p1", "paragraph", "The first section's paragraph, rewritten."},
		[3]string{"h2", "heading", "# Findings"}, [3]string{"p2", "paragraph", "The second section's paragraph."})
	oneSection, oneSectionBlocks := documentOf(
		[3]string{"h1", "heading", "# Survey"}, [3]string{"p1", "paragraph", "The first section's paragraph, rewritten."})
	for _, write := range []struct {
		name, markdown string
		blocks         []pmdoc.BlockOffset
	}{
		{"a document's windows inserted (refsindex.WriteDocumentWindows)", twoSections, twoSectionsBlocks},
		{"a document's window rewritten (refsindex.WriteDocumentWindows)", rewritten, rewrittenBlocks},
		{"a document's window dropped (refsindex.WriteDocumentWindows)", oneSection, oneSectionBlocks},
	} {
		checkWrite(write.name, func(tx pgx.Tx) int64 {
			if err := refsindex.WriteDocumentWindows(ctx, tx, notes, write.markdown, write.blocks); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			return 0
		})
	}
	checkWrite("a window whose text becomes blank", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `select embedding_windows_enqueue('comment_block','comment_block/oracle','[{"suffix":"current","text":" ","covers":["b1"]}]')`)
		return 0
	})
	checkWrite("the delete of a whole-text row (docs/block_index.go)", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from embeddings where kind = 'comment' and id = 'every-write-comment'`)
		return 0
	})
	checkWrite("a delete of an issue's row", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from embeddings where kind = 'issue' and id = 'EVRY-1'`)
		return 0
	})
	queueIssue := func(tx pgx.Tx, key string) {
		mustExec(t, tx, `insert into embedding_queue (kind,id,text_snapshot,content_hash)
			select 'issue', key, body, `+contentHash("body")+`
			from (select key, issue_embedding_text(title, issue_embedding_spec(key)) as body
				from issues where key = $1) s on conflict (kind,id) do nothing`, key)
	}
	checkWrite("an issue enqueued again", func(tx pgx.Tx) int64 {
		queueIssue(tx, "EVRY-1")
		return 0
	})
	checkWrite("an embedding result stored", func(tx pgx.Tx) int64 {
		saveHeadIssueVector(t, tx, "EVRY-1", configuredIdentity)
		return 0
	})
	checkWrite("a title edit that makes an issue wait", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update issues set title = 'An issue a primary document moved to, edited' where key = 'EVRY-2'`)
		return 0
	})
	checkWrite("settling blank queued text", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from embedding_queue where text_snapshot !~ '[^[:space:]]'`)
		return 0
	})
	if marks := checkWrite("a retry changes only queue retry fields", func(tx pgx.Tx) int64 {
		queueIssue(tx, "EVRY-2")
		mustExec(t, tx, `update embedding_queue set attempt_count = attempt_count + 1,
			next_attempt_at = now() + interval '5 seconds' where kind='issue' and id='EVRY-2'`)
		return 0
	}); marks > 1 {
		t.Errorf("queue fixture and its retry wrote %d marks, want at most the fixture's mark", marks)
	}
	checkWrite("an issue dies after the model refuses its current text", func(tx pgx.Tx) int64 {
		queueIssue(tx, "EVRY-2")
		mustExec(t, tx, `update embedding_queue set dead=true, dead_model=$1 where kind='issue' and id='EVRY-2'`, configuredIdentity)
		return 0
	})
	checkWrite("a foreign dead issue is readmitted", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update embedding_queue set dead=false, dead_model=null where kind='issue' and id='EVRY-2'`)
		return 0
	})
	checkWrite("a foreign vector is cleared and its text waits", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update embeddings set embedding=null, embedded_hash=null, model=null
			where kind='document_block' and id='document_block/oracle#foreign'`)
		mustExec(t, tx, `insert into embedding_queue (kind,id,text_snapshot,content_hash,pending_since)
			select kind,id,text_snapshot,content_hash,pending_since from embeddings
			where kind='document_block' and id='document_block/oracle#foreign'
			on conflict (kind,id) do nothing`)
		return 0
	})

	checkWrite("the seed's vector writes (cmd/dispatch-seed)", func(tx pgx.Tx) int64 {
		literal := embed.Literal(oneVector())
		mustExec(t, tx, `
			update embeddings e
			   set embedding = v.embedding::vector, model = $1, embedded_hash = e.content_hash,
			       embedded_at = $2, pending_since = $2
			  from unnest($3::text[], $4::text[], $5::text[]) as v (kind, id, embedding)
			 where e.kind = v.kind and e.id = v.id`, configuredIdentity, time.Now(),
			[]string{"document_block", "message_block"}, []string{"document_block/oracle#pending", "message_block/oracle#pending"},
			[]string{literal, literal})
		mustExec(t, tx, `delete from embedding_queue q using embeddings e
			where e.kind = q.kind and e.id = q.id and e.embedded_hash = q.content_hash
			and (q.kind,q.id) in (('document_block','document_block/oracle#pending'),('message_block','message_block/oracle#pending'))`)
		return 0
	})

	checkWrite("a source's re-import, delete then insert (architecture/components.go)", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from components where project_key = $1 and source_id = 1`, project)
		for _, id := range []string{"new-a", "new-b", "new-c"} {
			insertComponent(t, tx, project, id, 906)
		}
		return 0
	})
	checkWrite("a result's insert", func(tx pgx.Tx) int64 {
		insertCheckResult(t, tx, "EVRY-3", notes)
		return 0
	})
	checkWrite("a handoff's insert", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `insert into handoffs (issue_key, phase, version, body, author)
			values ('EVRY-3', 'implement', 1, '{}', '{"kind":"user","id":"alice"}'::jsonb)`)
		return 0
	})
	checkWrite("an issue's delete, which cascades to its result and its handoff", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from issues where key = 'EVRY-3'`)
		return 0
	})
	checkWrite("a document's delete, which cascades to a result through check_artifact_id", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `delete from artifacts where id = $1`, checked)
		return 0
	})
	checkWrite("route_roster's upsert", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `insert into route_roster (answered, sessions, sent_at, expires_at)
			values (true, '[{"session_id":"s-one"},{"session_id":"s-two"},{"session_id":"s-three"}]'::jsonb, now(), now() + interval '5 seconds')
			on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions,
			  sent_at = excluded.sent_at, expires_at = excluded.expires_at`)
		return 0
	})

	checkWrite("every waiting issue embedded, so that the next edit's issue waits alone", func(tx pgx.Tx) int64 {
		rows, err := tx.Query(ctx, `select key from issues where issue_embedding_text(title, issue_embedding_spec(key)) ~ '[^[:space:]]' order by key`)
		if err != nil {
			t.Fatalf("list the issues with text: %v", err)
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatalf("list the issues with text: %v", err)
		}
		for _, key := range keys {
			saveHeadIssueVector(t, tx, key, configuredIdentity)
		}
		return 0
	})
	var edited time.Time
	checkWrite("two title edits, four and three hours old, of the one issue that waits", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `update issues set title = 'The first new title', created_at = now() - interval '5 hours' where key = 'EVRY-2'`)
		mustExec(t, tx, `update issues set title = 'The one issue that waits' where key = 'EVRY-2'`)
		mustExec(t, tx, `update search_upkeep_marks set written_at = now() - interval '4 hours' where source = 'issue_text' and key = 'EVRY-2'`)
		if err := tx.QueryRow(ctx, `update search_upkeep_marks set written_at = now() - interval '3 hours'
			where id = (select max(id) from search_upkeep_marks where source = 'issue_text' and key = 'EVRY-2') returning written_at`).Scan(&edited); err != nil {
			t.Fatalf("give the newest edit its age: %v", err)
		}
		return 0
	})
	if waiting := readHeadCoverage(t, database, configuredIdentity).Kinds.Issue; waiting.Lacking != 1 {
		t.Errorf("one issue waits, and the report says %+v", waiting)
	}
	requireHeadAge(t, database, edited, configuredIdentity, func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.Issue })

	checkWrite("a stored window old enough to win the age probe before truncation", func(tx pgx.Tx) int64 {
		headWindowVector(t, tx, "before-truncate#1", configuredIdentity, "very old stored text", "2025-01-01")
		return 0
	})

	checkWrite("a truncate of embeddings", func(tx pgx.Tx) int64 {
		var rows int64
		if err := tx.QueryRow(ctx, `select count(*) from embeddings`).Scan(&rows); err != nil {
			t.Fatalf("count embeddings' rows: %v", err)
		}
		mustExec(t, tx, `truncate embeddings`)
		return rows
	})
	written := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	checkWrite("a new queued window after the truncate", func(tx pgx.Tx) int64 {
		mustExec(t, tx, `select embedding_windows_enqueue('document_block','after-truncate','[{"suffix":"1","text":"new text","covers":["b1"]}]')`)
		mustExec(t, tx, `update embedding_queue set pending_since=$1 where id='after-truncate#1'`, written)
		return 0
	})
	deps, hold := takeTestQueue(t, Deps{Store: database, Embedder: newPlaceEmbedder(configuredIdentity)})
	defer releaseTestQueue(t, hold)
	queued, scanErr := coverageItems(ctx, q, `select kind,id,content_hash from embedding_queue where id='after-truncate#1'`)
	if scanErr != nil || len(queued) != 1 {
		t.Fatalf("read new window: %v, %v", queued, scanErr)
	}
	if n, _, err := storeQueued(ctx, deps, queued, []string{embed.Literal(oneVector())}, false); err != nil || n != 1 {
		t.Fatalf("store the new window: %d, %v", n, err)
	}
	requireHeadAge(t, database, written, foreignIdentity, func(r model.SearchCoverage) model.SearchCoverageCounts { return r.Kinds.DocumentBlock })
	requireHeadAnswer(t, database, "after the new window store")
	_, err := q.Exec(ctx, `truncate embedding_queue`)
	if !store.ReadSQLState(err).Is(pgerrcode.ObjectNotInPrerequisiteState) {
		t.Fatalf("truncate embedding_queue returned %v, want SQLSTATE %s", err, pgerrcode.ObjectNotInPrerequisiteState)
	}
	requireHeadAnswer(t, database, "after the refused queue truncate")
	if running {
		waitForHeadCoverage(t, database)
		requireHeadAnswer(t, database, "after upkeep drained")
	}
}

func TestARecountCountsEveryRowWrittenWithItsTriggersOff(t *testing.T) {
	t.Parallel()
	database := openHeadCoverage(t)
	const project = "OFFT"
	seedIssue(t, database, project, "OFFT-1", "An issue whose title is written with its trigger off")
	seedIssue(t, database, project, "OFFT-2", "An issue whose spec is written with its triggers off")
	document := seedSpec(t, database.Pool, project, "OFFT-2", "## Summary\n\nThe first version.\n")
	saveHeadIssueVector(t, database.Pool, "OFFT-1", configuredIdentity)
	saveHeadIssueVector(t, database.Pool, "OFFT-2", configuredIdentity)
	headWindowVector(t, database.Pool, "off#deleted", configuredIdentity, "A window deleted with its table's triggers off", "2025-01-02")
	seedComponentsArchitecture(t, database.Pool, project, 907)
	stop := headCoverageWorker(t, database, nil)()
	waitForHeadCoverage(t, database)
	stop()
	requireHeadAnswer(t, database, "before the writes with triggers off")

	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = 'A title written with its trigger off' where key = 'OFFT-1'`)
		mustExec(t, q, `insert into issues (key, project_key, number, title, created_by, rank)
			values ('OFFT-3', $1, 100, 'An issue written with its triggers off', '{"kind":"user","id":"alice"}', 'A')`, project)
	})
	withTableTriggersOff(t, database, "artifact_versions", func(q querier) {
		mustExec(t, q, `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 1`,
			document, "## Summary\n\nThe first version, written in place.\n")
		addVersion(t, q, document, 2, "## Summary\n\nA version written with its table's triggers off.\n")
	})
	withTableTriggersOff(t, database, "embeddings", func(q querier) {
		mustExec(t, q, `delete from embeddings where kind = 'document_block' and id = 'off#deleted'`)
		headWindowVector(t, q, "off#stored", foreignIdentity, "A window stored with its table's triggers off", "2025-01-01")
	})
	withTableTriggersOff(t, database, "embedding_queue", func(q querier) {
		mustExec(t, q, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
			values ('comment_block', 'off#queued', 'A window queued with its table''s triggers off', 'queued')`)
	})
	withTableTriggersOff(t, database, "components", func(q querier) {
		insertComponent(t, q, project, "written-with-its-triggers-off", 907)
	})
	withTableTriggersOff(t, database, "check_results", func(q querier) { insertCheckResult(t, q, "OFFT-1", document) })
	withTableTriggersOff(t, database, "handoffs", func(q querier) {
		mustExec(t, q, `insert into handoffs (issue_key, phase, version, body, author)
			values ('OFFT-1', 'implement', 1, '{}', '{"kind":"user","id":"alice"}'::jsonb)`)
	})
	if counted := notIndexedCountsOf(t, readHeadCoverage(t, database, configuredIdentity))["component"]; counted != 0 {
		t.Fatalf("before the recount the report counts %d components, want none: the component written with its triggers off left a mark", counted)
	}

	if active, err := (CountsDeps{Store: database}).recountUpkeep(t.Context()); err != nil || !active {
		t.Fatalf("recount returned active=%t, %v", active, err)
	}
	requireHeadAnswer(t, database, "after one recount")
}

// A recount measures one snapshot and adds what it found to the counts. A write that commits between
// the two is in its own marks alone, and a write that committed before the snapshot but that no worker
// has applied is in the measurement and in its marks.
func TestARecountBesideAnOpenWriteLosesAndDoublesNothing(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openHeadCoverage(t)
	const project = "LIVE"
	seedComponentsArchitecture(t, database.Pool, project, 903)
	for _, writer := range []string{"A", "B"} {
		for _, state := range []string{"EDITED", "DELETED", "EMBEDDED"} {
			seedIssue(t, database, project, "LIVE-"+writer+"-"+state, "An issue writer "+writer+" writes")
		}
		saveHeadIssueVector(t, database.Pool, "LIVE-"+writer+"-EDITED", configuredIdentity)
		headWindowVector(t, database.Pool, "live#"+writer+"-deleted", configuredIdentity, "A window the writer deletes", "2025-01-02")
		insertComponent(t, database.Pool, project, "deleted-"+writer, 903)
	}
	apply := func(stage string) {
		t.Helper()
		stop := headCoverageWorker(t, database, nil)()
		waitForHeadCoverage(t, database)
		stop()
		requireHeadAnswer(t, database, stage)
	}
	apply("before the writes")
	withTableTriggersOff(t, database, "components", func(q querier) {
		insertComponent(t, q, project, "what-the-recount-adds", 903)
	})

	begin := func(what string) pgx.Tx {
		t.Helper()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", what, err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	write := func(writer string) pgx.Tx {
		t.Helper()
		tx := begin("writer " + writer)
		mustExec(t, tx, `update issues set title = title || ', edited' where key = $1`, "LIVE-"+writer+"-EDITED")
		mustExec(t, tx, `delete from issues where key = $1`, "LIVE-"+writer+"-DELETED")
		saveHeadIssueVector(t, tx, "LIVE-"+writer+"-EMBEDDED", configuredIdentity)
		mustExec(t, tx, `delete from embeddings where kind = 'document_block' and id = $1`, "live#"+writer+"-deleted")
		headWindowVector(t, tx, "live#"+writer+"-stored", foreignIdentity, "A window the writer stores", "2025-01-03")
		mustExec(t, tx, `delete from components where project_key = $1 and id = $2`, project, "deleted-"+writer)
		insertComponent(t, tx, project, "inserted-"+writer, 903)
		insertComponent(t, tx, project, "inserted-"+writer+"-too", 903)
		return tx
	}
	if err := write("A").Commit(ctx); err != nil {
		t.Fatalf("commit writer A: %v", err)
	}
	open := write("B")
	hold := begin("the hold on the components' count")
	tag, err := hold.Exec(ctx, `select from search_upkeep_counts where kind = 'component' for update`)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the components' count: %v (rows %d)", err, tag.RowsAffected())
	}

	recounted := make(chan error, 1)
	go func() {
		_, err := (CountsDeps{Store: database}).recountUpkeep(ctx)
		recounted <- err
	}()
	storetest.WaitForLockWaiters(t, hold, 1)
	if err := open.Commit(ctx); err != nil {
		t.Fatalf("commit writer B while the recount waits to add its counts: %v", err)
	}
	if err := hold.Rollback(ctx); err != nil {
		t.Fatalf("end the hold: %v", err)
	}
	if err := testwait.Receive(t, "the recount to end once the hold ended", recounted); err != nil {
		t.Fatalf("the recount beside the writers: %v", err)
	}
	requireHeadAnswer(t, database, "after the recount")
	apply("once the worker applied both writers' marks")
}

func seedComponentsArchitecture(t *testing.T, q querier, project string, snapshot int) {
	t.Helper()
	mustExec(t, q, `insert into projects (key, name, default_assignee) values ($1, 'Test', 'alice') on conflict (key) do nothing`, project)
	mustExec(t, q, `insert into architecture_sources (project_key, id, repo, branch, installation_id, created_by)
		values ($1, 1, 'live/arch', 'main', 1, '{"kind":"system","id":"test"}')`, project)
	mustExec(t, q, `insert into architecture_snapshots (id, project_key, commit, files) values ($2, $1, 'c1', '{}')`, project, snapshot)
}

func insertComponent(t *testing.T, q querier, project, id string, snapshot int) {
	t.Helper()
	mustExec(t, q, `insert into components (project_key, id, title, prose, snapshot_id, source_id) values ($1, $2, $2, '', $3, 1)`,
		project, id, snapshot)
}

func insertCheckResult(t *testing.T, q querier, issue, document string) {
	t.Helper()
	mustExec(t, q, `insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, verdict, actor)
		values ($1, $1, $2::uuid, 'k1', 1, 'a-check-sha', 'tester', repeat('a', 40), 'pass', '{"kind":"user","id":"alice"}'::jsonb)`,
		issue, document)
}
