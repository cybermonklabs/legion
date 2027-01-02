import re, shutil
O, W = '/legion/scratch/tmp/fd/p7/o/', '/legion/scratch/tmp/fd/p7/w/'
S = 'packages+envoy+internal+dispatch+store+'
C = 'packages+envoy+cmd+dispatch+'
OLD = ['block_grammar_owed', 'refs_decisions_forms_owed', 'refs_decisions_forms_seed_owed', 'refs_grammar_owed', 'refs_one_source_owed',
       'refs_one_source_seed_cursor', 'refs_one_source_seed_owed', 'refs_result_forms_owed', 'refs_store_forms_owed']


class File:
    def __init__(self, name):
        self.name, self.text = name, open(O + name, encoding='utf-8').read()

    def one(self, old, new):
        assert self.text.count(old) == 1, (self.name, self.text.count(old), old[:90])
        self.text = self.text.replace(old, new)
        return self

    def lines(self, names, form):
        for name in names:
            found = re.findall(form % re.escape(name), self.text, re.M)
            assert len(found) == 1, (self.name, name, found)
            self.text = self.text.replace(found[0], '', 1)
        return self

    def done(self):
        open(W + self.name, 'w', encoding='utf-8').write(self.text)


f = File('packages+envoy+cmd+dispatch-seed+settle.go')
f.one('''	if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
		return fmt.Errorf("empty the block grammar queue: %w", err)
	}
''', '''	if held, err := schemaCarriesTable(ctx, r.database, "block_grammar_owed"); err != nil {
		return err
	} else if held {
		if _, err := r.database.Pool.Exec(ctx, `delete from block_grammar_owed`); err != nil {
			return fmt.Errorf("empty the block grammar queue of an earlier release: %w", err)
		}
	}
''')
f.one("	       (select count(*) from block_grammar_owed),\n", '')
f.one("var blocks, grammar, items,", "var blocks, items,").one("Scan(&blocks, &grammar, &items,", "Scan(&blocks, &items,")
f.one("if blocks|grammar|items|", "if blocks|items|").one("%d bodies owed a grammar pass, ", "").one("			blocks, grammar, items,", "			blocks, items,")
f.done()

f = File('packages+dispatch+e2e+reset.ts')
f.lines([n for n in OLD if n != 'refs_one_source_seed_cursor'], r'^  "%s",\n')
f.one('''  refs_one_source_seed_cursor: {
    class: "server",
    reason:
      "no server of this build reads it, and the release before's forms duty would start its stored-edge repair again from an emptied one",
  },
''', '').done()

f = File('packages+envoy+ARCHITECTURE.md')
f.one("  The scopes of documents go to `refs_grammar_owed` too, where the release before this queue held them looks for them; this build writes that queue and never reads it.\n",
      "  One text can have a row for each of several rules (the key is `kind`, `id` and `rule`), so a build that settles the row of its rule leaves the text owed to the other.\n").done()

File('packages+envoy+internal+dispatch+api+apitest+object_node_address.go').one('''	`with grammar as (delete from refs_grammar_owed where id = $1::uuid)
	 delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`,
''', '''	`delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`,
''').done()

f = File('packages+envoy+internal+dispatch+asks+answer_event_test.go')
f.lines(['refs_decisions_forms_owed', 'refs_store_forms_owed', 'refs_result_forms_owed', 'refs_one_source_owed'], r"^		union all select '%s' from .*\n").done()

f = File(C + 'twobuild_documents_test.go')
f.one('''			                 where o.id = $1::uuid and (o.kind <> 'scope'
			                   or exists (select from refs_grammar_owed g where g.kind = o.kind and g.id = o.id))), '')
''', '''			                 where o.id = $1::uuid), '')
''').done()

f = File(C + 'twobuild_excerpts_test.go')
f.one('''		var owedQueues []string
		for _, queue := range []string{
			"refs_forms_owed",
			"refs_decisions_forms_owed",
			"refs_store_forms_owed",
			"refs_result_forms_owed",
			"refs_one_source_owed",
		} {
			if hasTable(t, side.database, queue) {
				owedQueues = append(owedQueues, queue)
			}
		}
''', '')
f.one('''			for _, queue := range owedQueues {
				if _, err := tx.Exec(ctx, `delete from `+queue+` where kind = 'artifact' and id = $1::uuid`, docID); err != nil {
					return err
				}
			}
''', '''			if _, err := tx.Exec(ctx, `delete from refs_forms_owed where kind = 'artifact' and id = $1::uuid`, docID); err != nil {
				return err
			}
''').done()

f = File(C + 'twobuild_reference_queue_test.go')
start = f.text.index('func TestTextsThatWaitInThePreviousBuildsQueueAreReadAgain(')
end = f.text.index('\n}\n', start) + 3
f.text = f.text[:start].rstrip('\n') + '\n' + ('\n' + f.text[end:].lstrip('\n') if f.text[end:].strip() else '')
f.one('	"github.com/sjawhar/envoy/internal/dispatch/docs"\n', '').one('	"github.com/sjawhar/envoy/internal/testwait"\n', '')
f.done()

f = File(S + 'queue_trigger_owners_test.go')
f.one('''var queueTables = []string{
	"refs_forms_owed", "refs_grammar_owed", "refs_decisions_forms_owed",
}

const queueRowsSQL = `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (
	select 'forms:' || kind || ':' || right(id::text, 2) as entry from refs_forms_owed
	union all select 'grammar:' || kind || ':' || right(id::text, 2) from refs_grammar_owed
	union all select 'decisions:' || kind || ':' || right(id::text, 2) from refs_decisions_forms_owed) stored`
''', '''var queueNames = map[string]string{
	"refs_forms_owed": "forms", "refs_grammar_owed": "grammar", "refs_decisions_forms_owed": "decisions",
}

func queueTables(t *testing.T, tx pgx.Tx) []string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select name from unnest($1::text[]) name where to_regclass('public.' || name) is not null`,
		slices.Sorted(maps.Keys(queueNames)))
	if err != nil {
		t.Fatal(err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return tables
}
''')
f.one('''	"context"
	"strings"
	"testing"
''', '''	"context"
	"maps"
	"slices"
	"strings"
	"testing"
''')
f.text = f.text.replace('forms:scope:d1 grammar:scope:d1"', 'forms:scope:d1"')
f.one(' forms:scope:d2 grammar:scope:d1 grammar:scope:d2"},\n	{name: "an ask that moves queues its comments', ' forms:scope:d2"},\n	{name: "an ask that moves queues its comments')
f.one(' forms:scope:d2 grammar:comment:c3 grammar:comment:c4 grammar:comment:c5 grammar:scope:d1 grammar:scope:d2"}', ' forms:scope:d2"}')
f.one('''	statements := []string{}
	if before != "" {
		statements = append(statements, before)
	}
	for _, table := range queueTables {
''', '''	statements := []string{}
	if before != "" {
		statements = append(statements, before)
	}
	for _, table := range queueTables(t, tx) {
''')
f.one('''	var stored string
	if err := tx.QueryRow(t.Context(), queueRowsSQL).Scan(&stored); err != nil {
''', '''	var entries []string
	for _, table := range queueTables(t, tx) {
		entries = append(entries, "select '"+queueNames[table]+":' || kind || ':' || right(id::text, 2) as entry from "+table)
	}
	var stored string
	if err := tx.QueryRow(t.Context(), `select coalesce(string_agg(entry, ' ' order by entry collate "C"), '') from (`+
		strings.Join(entries, " union all ")+`) stored`).Scan(&stored); err != nil {
''')
start = f.text.index('func closeQueueTables('); end = f.text.index('\n}\n', start) + 4
f.text = f.text[:start] + f.text[end:]
f.text = f.text.replace('				closeQueueTables(t, tx)\n', '				queueExec(t, tx, "alter table refs_forms_owed enable row level security")\n')
f.one('''		var ownedWithTheTables bool
''', '''		var ownedWithTheTable bool
''')
f.one("			(select bool_and(c.relowner = p.proowner) from pg_class c where c.oid = any($2::text[]::regclass[]))\n",
      "			(select c.relowner = p.proowner from pg_class c where c.oid = 'public.refs_forms_owed'::regclass)\n")
f.one('"public."+test.function, queueTables).Scan(&callers, &ownedWithTheTables)', '"public."+test.function).Scan(&callers, &ownedWithTheTable)')
f.one('!ownedWithTheTables {', '!ownedWithTheTable {')
f.one('and its owner owns the tables it writes: %t", test.function, callers, ownedWithTheTables)', 'and its owner owns the table it writes: %t", test.function, callers, ownedWithTheTable)')
f.done()

File(S + 'refs_forms_migrations_test.go').one('''	assertOwedIn(t, store, queue, scope)

	assertOwedIn(t, store, "refs_grammar_owed", scope)
	assertOwedIn(t, store, "block_grammar_owed")
}
''', '''	assertOwedIn(t, store, queue, scope)
}
''').done()

f = File(S + 'row_security_classes.go')
f.lines(OLD, r'^	"%s": +\{Class: RowSecurityServer.*\n').done()
f = File(S + 'row_security_migrations.go')
f.one('''var droppedTables = RowSecurityList{
''', '''var droppedTables = RowSecurityList{
	"block_grammar_owed":        {Class: RowSecurityServer, Holds: "an item whose blocks a worker owes a read", Requests: true, Surface: "content", Activated: true},
''').done()
File(S + 'row_security_content.go').one('	"block_grammar_owed", "check_state_pull_scope_owed",', '	"check_state_pull_scope_owed",').done()
File(S + 'row_security_content_test.go').one('		"block_grammar_owed check_state_pull_scope_owed', '		"check_state_pull_scope_owed').done()
File(S + 'row_security_open_role_test.go').one('	"pull_request_texts", "refs_one_source_seed_cursor",\n', '	"pull_request_texts",\n').done()
f = File(S + 'store_test.go')
f.lines(OLD, r'^		"%s",\n').lines([n + '_enqueued' for n in OLD if n != 'refs_one_source_seed_cursor'], r'^		"%s",\n').done()
File(S + 'table_statements.txt').lines(OLD, r'^%s duty .*\n').done()

File('packages+envoy+loadtest+job+ask-comparison-run.sh').one('''  sql_dispatch -c 'truncate refs_grammar_owed, refs_forms_owed, refs_decisions_forms_owed, refs_decisions_forms_seed_owed,
    refs_store_forms_owed, refs_result_forms_owed, refs_one_source_owed, refs_one_source_seed_owed' >/dev/null ||
    fail "could not empty the queues of the texts whose references the seed indexed"
''', '''  sql_dispatch -c "do \\$\\$ declare queue text; begin
      foreach queue in array array['refs_forms_owed', 'refs_grammar_owed', 'refs_decisions_forms_owed', 'refs_decisions_forms_seed_owed',
        'refs_store_forms_owed', 'refs_result_forms_owed', 'refs_one_source_owed', 'refs_one_source_seed_owed'] loop
        if to_regclass('public.' || queue) is not null then execute format('truncate public.%I', queue); end if;
      end loop;
    end \\$\\$" >/dev/null ||
    fail "could not empty the queues of the texts whose references the seed indexed"
''').done()

names = ', '.join("'%s'" % n for n in OLD)
f = File('packages+envoy+scripts+card-questions.sh')
f.one('    one_source="$(pg_url_run', '    old_queues="$(pg_url_run')
f.one("unnest(array['refs_one_source_owed', 'refs_one_source_seed_owed', 'refs_one_source_seed_cursor']) as t(name)", "unnest(array[%s]) as t(name)" % names)
f.text = f.text.replace('${workdir}/one-source.err', '${workdir}/old-queues.err')
f.one('unknown "the read of which one-source tables the database has failed"', 'unknown "the read of which queues of an earlier build the database has failed"')
f.one('# one_source is a list of table names, one argument each', '# old_queues is a list of table names, one argument each')
f.one('--one-source-tables $one_source ', '--old-queues $old_queues ')
f.done()
f = File('packages+envoy+scripts+card_questions.py')
f.one('''    after it, and the seed's artifact cursor is ended, or that release's server would seed the
    loaded documents. --one-source-tables names those tables the database has, since an older
    build migrates none."""
''', '''    after it, and the seed's artifact cursor is ended, or that release's server would seed the
    loaded documents. --old-queues names the queues of an earlier build that the database has:
    this build's database has none."""
''')
f.one('''        for queue in ("refs_grammar_owed", "refs_forms_owed", "refs_decisions_forms_owed", "refs_decisions_forms_seed_owed",
                      "refs_result_forms_owed", "refs_store_forms_owed", "block_grammar_owed"):
            out.append("delete from %s where id = any(%s);" % (queue, ids))
''', '''        cursor = "refs_one_source_seed_cursor"
        for queue in ["refs_forms_owed"] + [name for name in args.old_queues if name != cursor]:
            out.append("delete from %s where id = any(%s);" % (queue, ids))
''')
f.one('''        for queue in ("refs_one_source_owed", "refs_one_source_seed_owed"):
            if queue in args.one_source_tables:
                out.append("delete from %s where kind = 'artifact' and id = any(%s);" % (queue, ids))
        if "refs_one_source_seed_cursor" in args.one_source_tables:
            out.append("update refs_one_source_seed_cursor set done_at = coalesce(done_at, now()) where kind = 'artifact';")
''', '''        if cursor in args.old_queues:
            out.append("update %s set done_at = coalesce(done_at, now()) where kind = 'artifact';" % cursor)
''')
f.one('"--one-source-tables"', '"--old-queues"').done()
f = File('packages+envoy+scripts+card_questions_launcher_test.py')
f.one('''ONE_SOURCE_READ = (
    "select t.name from unnest(array['refs_one_source_owed', "
    "'refs_one_source_seed_owed', 'refs_one_source_seed_cursor']) as t(name)\\n"
''', '''OLD_QUEUES_READ = (
    "select t.name from unnest(array['block_grammar_owed', 'refs_decisions_forms_owed', "
    "'refs_decisions_forms_seed_owed', 'refs_grammar_owed', 'refs_one_source_owed', "
    "'refs_one_source_seed_cursor', 'refs_one_source_seed_owed', 'refs_result_forms_owed', "
    "'refs_store_forms_owed']) as t(name)\\n"
''')
f.one('        one_source, accessor, prepared, removed = launched.statements', '        old_queues, accessor, prepared, removed = launched.statements')
f.one('        self.assertEqual(one_source[-2:], ["-c", ONE_SOURCE_READ])', '        self.assertEqual(old_queues[-2:], ["-c", OLD_QUEUES_READ])').done()

File('packages+envoy+internal+dispatch+store+internal+functionlist+functions.go').one(
    """		fmt.Fprintf(&out, "\\nvar %s = map[string]struct{}{\\n", entry.name)
		for _, name := range namesOf(classes, entry.class) {
			fmt.Fprintf(&out, "\\t%q: {},\\n", name)
		}
		out.WriteString("}\\n")
""", """		fmt.Fprintf(&out, "\\nvar %s = nameSet(\\n", entry.name)
		for _, name := range namesOf(classes, entry.class) {
			fmt.Fprintf(&out, "\\t%q,\\n", name)
		}
		out.WriteString(")\\n")
""").done()
f = File(S + 'classof.go')
f.one("""
// MigrationFunctionClass is what""", """
func nameSet(names ...string) map[string]struct{} {
	set := make(map[string]struct{}, len(names))
	for _, name := range names {
		set[name] = struct{}{}
	}
	return set
}

// MigrationFunctionClass is what""").done()
f = File(S + 'sqlfunctions_generated.go')
f.one('	"refs_decisions_forms_owe_inserted_comment_block_refs": {},\n', '')
f.text = re.sub(r'^(\t"[^"]+"): +\{\},$', r'\1,', f.text, flags=re.M)
f.text = re.sub(r'= map\[string\]struct\{\}\{\n', '= nameSet(\n', f.text)
f.text = re.sub(r'^\}$', ')', f.text, flags=re.M)
f.done()
f = File('packages+envoy+internal+dispatch+refs+refs_forms_owed_test.go')
f.one("""func TestRebuildRefsKeepsAScopeOwedSinceItStarted(""", """func TestASaveOwesATextThatALaterRuleOwesToo(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	seedRefsIssue(t, database)
	var comment string
	if err := database.Pool.QueryRow(ctx, `insert into comments (issue_key, author, body)
		values ('CORE-1', '{"kind":"user","id":"alice"}', 'First') returning id::text`).Scan(&comment); err != nil {
		t.Fatalf("write the comment: %v", err)
	}
	settleFormsQueue(t, database.Pool)
	if _, err := database.Pool.Exec(ctx, `insert into refs_forms_owed (kind, id, rule) values ('comment', $1, $2)`, comment, RefsFormsRule+1); err != nil {
		t.Fatalf("owe the comment by the rule after this build's: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `update comments set body = 'See CORE-1.' where id = $1`, comment); err != nil {
		t.Fatalf("save the comment: %v", err)
	}
	owed, err := ListOwedAfter(ctx, database.Pool, Owed{}, 10)
	if err != nil || len(owed) != 1 || owed[0].ID != comment {
		t.Fatalf("after the save this build reads %+v (%v), want the comment alone", owed, err)
	}
	if _, err := SettleOwed(ctx, database.Pool, owed[0]); err != nil {
		t.Fatalf("settle the comment: %v", err)
	}
	var rules []int64
	if err := database.Pool.QueryRow(ctx, `select array(select rule from refs_forms_owed where kind = 'comment' and id = $1)`, comment).Scan(&rules); err != nil {
		t.Fatalf("read the rules that still owe the comment: %v", err)
	}
	if !slices.Equal(rules, []int64{RefsFormsRule + 1}) {
		t.Errorf("after this build settled the comment, the rules %v owe it, want the later one alone", rules)
	}
}

func TestRebuildRefsKeepsAScopeOwedSinceItStarted(""").done()
older = "alter table refs_forms_owed drop constraint refs_forms_owed_pkey, drop column rule, add constraint refs_forms_owed_pkey primary key (kind, id)"
File('packages+envoy+cmd+dispatch-seed+seed_test.go').one("		alter table refs_forms_owed drop column rule;\n", "		" + older + ";\n").done()
f = File('packages+envoy+cmd+dispatch-seed+write_stored_questions_test.go')
f.one('	exec("drop the column rule", `alter table refs_forms_owed drop column rule`)\n', '	exec("drop the column rule", `' + older + '`)\n')
f.one('	exec("put the column rule back", `alter table refs_forms_owed add column rule bigint not null default 1`)\n', """	exec("put the column rule back", `alter table refs_forms_owed drop constraint refs_forms_owed_pkey, add column rule bigint not null default 1,
		add constraint refs_forms_owed_pkey primary key (kind, id, rule)`)
""").done()
import glob, os, subprocess
subprocess.run(['gofmt', '-w'] + glob.glob(W + '*.go'), check=True)
for path in sorted(glob.glob(W + '*.go')):
    text = open(path, encoding='utf-8').read()
    block = re.search(r'^import \((.*?)^\)', text, re.M | re.S)
    for alias, imported in re.findall(r'^\s+(\w+ )?"([^"]+)"', block.group(1) if block else '', re.M):
        name = alias.strip() or re.sub(r'^v\d+$', '', imported.split('/')[-1]) or imported.split('/')[-2]
        if name != '_' and not re.search(r'\b%s\.' % re.escape(name), text[block.end():]):
            print('unused import', os.path.basename(path), imported)
print('edited')
