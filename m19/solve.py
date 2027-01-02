import re, pathlib, shutil, subprocess, sys

ROOT = pathlib.Path('/legion/scratch/tmp/m19')
X, S = ROOT / 'x', ROOT / 's'
E = 'packages/envoy/'
I = E + 'internal/dispatch/'
HUNK = re.compile(r'<<<<<<< [^\n]*\n(.*?)\|\|\|\|\|\|\| [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n', re.S)
OLD = ('refs_grammar_owed', 'block_grammar_owed', 'refs_decisions_forms_owed', 'refs_decisions_forms_seed_owed', 'refs_store_forms_owed',
       'refs_result_forms_owed', 'refs_one_source_owed', 'refs_one_source_seed_owed')
CURSOR = 'refs_one_source_seed_cursor'
out = {}


def load(path):
    if path not in out:
        out[path] = (X / path).read_text()
    return out[path]


def hunks(path, *picks):
    text = load(path)
    found = HUNK.findall(text)
    assert len(found) == len(picks), (path, len(found), len(picks))
    it = iter(picks)
    out[path] = HUNK.sub(lambda _: next(it), text)


def sub(path, old, new, count=1):
    text = load(path)
    assert text.count(old) == count, (path, old[:90], text.count(old))
    out[path] = text.replace(old, new)


hunks(E + 'ARCHITECTURE.md', '''  The rule is part of the key, so a write owes its text for the present rule beside what a later rule owes for it.
  No server drains a message's row: a message is read as the comment with its id, and its row waits for the copy that makes that comment.
''')
hunks(E + 'cmd/dispatch/twobuild_excerpts_test.go', '', '')
p = E + 'cmd/dispatch/twobuild_worker_leases_test.go'
t = load(p)
t, k = re.subn(r'\tpreviousRefsFormsLease .*?\tlegacyRefsFormsLease[^\n]*\n', '', t, flags=re.S)
assert k == 1
t = t.replace('const (\n\texcerptLeaseNamespace   int32 = 0x4C4F4F50\n)\n', 'const excerptLeaseNamespace int32 = 0x4C4F4F50\n')
assert 'const excerptLeaseNamespace int32' in t
t, k = re.subn(r'var formsLeases = [^\n]*\n\n', '', t)
assert k == 1
t, k = re.subn(r'\t"github.com/sjawhar/envoy/internal/dispatch/docs"\n', '', t)
assert k == 1
out[p] = t
for p in ('twobuild_release_one_deleted_texts_test.go', 'twobuild_release_one_index_test.go', 'twobuild_release_one_texts_test.go'):
    p = E + 'cmd/dispatch/' + p
    t = load(p)
    t, k = re.subn(r'append\(\[\]string\{([^}]*)\}, formsLeases\.\.\.\)', r'[]string{\1, docs.RefsFormsLease}', t)
    assert k == 1, p
    out[p] = t
p = E + 'cmd/dispatch/twobuild_release_one_moved_test.go'
t = load(p)
t, k = re.subn(r'var releaseOneQueueTables = \[\]string\{\n.*?\n\}\n', 'var releaseOneQueueTables = []string{"refs_forms_owed"}\n', t, flags=re.S)
assert k == 1
out[p] = t

p = I + 'store/queue_trigger_owners_test.go'
hunks(p, '''				if stored := queueRows(t, tx, queueTables); stored != storedByTheSet(test.stored, test.bridged) {
					t.Errorf("the write stores %q, want %q", stored, storedByTheSet(test.stored, test.bridged))
''')
p = I + 'store/refs_forms_owed_key_migration_test.go'
sub(p, 'strings.FieldsSeq(test.stored)', 'strings.FieldsSeq(storedByTheSet(test.stored, test.bridged))')

p = I + 'store/moved_posts_copy_test.go'
t = load(p)
t, k = re.subn(r'\tmarks := `select count\(\*\) from \(select kind, id from block_grammar_owed.*?\n\t\}\n',
               '''	mark := `select count(*) from refs_forms_owed where kind = 'comment' and id = $1`
	if owed := queryOne[int](t, ctx, database, "the owed mark", mark, shapes[storetest.ShapeOwedMark][0]); owed != 1 {
		t.Errorf("refs_forms_owed holds %d rows for the comment of a message that it owes, want 1", owed)
	}
''', t, flags=re.S)
assert k == 1
out[p] = t

p = I + 'store/storetest/message_shapes.go'
t = load(p)
t, k = re.subn(r'\tw\.exec\("the mark of (?!refs_forms_owed")[a-z_]*_owed", [^\n]*\n', '', t)
assert k == 8, k
out[p] = t.replace('body: "A message every queue owes, citing #b-1."', 'body: "A message the queue owes, citing #b-1."')
p = I + 'api/apitest/release_one_capture.go'
t = load(p)
for name in OLD:
    t, k = re.subn(r'\t"' + name + r'": +\{[^\n]*\n', '', t)
    assert k == 1, name
out[p] = subprocess.run(['gofmt'], input=t, capture_output=True, text=True, check=True).stdout

p = I + 'store/storetest/base_message_index.go'
sub(p, '''// what the base's write settles for the message in the same writes: its row of the whole
// grammar's queue (refs_grammar_owed), which the base's reconciliation of the message's own
// references settles, and its rows of the forms' queues, refs_forms_owed first and then the
// queues a delete from it relays into. A body equal to the one last indexed writes no block.
''', '''// what the base's write settles for the message in the same writes, its row of refs_forms_owed. A
// body equal to the one last indexed writes no block.
''')
t = load(p)
t, k = re.subn(r'''	if err := exec\("record the blocks indexed", `
		with grammar as [^\n]*\n		     forms as \((delete[^\n]*)\)\n(.*?)id, bodySum\); err != nil \{
		return err
	\}
	return exec\("settle the relayed forms queues", `.*?`, id\)
''', r'''	return exec("record the blocks indexed", `
		with forms as (\1)
\2id, bodySum)
''', t, flags=re.S)
assert k == 1
out[p] = t

# --- what the code still knows of the dropped tables
p = I + 'store/row_security_migrations.go'
sub(p, '''var droppedTables = RowSecurityList{
''', '''var droppedTables = RowSecurityList{
	"block_grammar_owed":     {Class: RowSecurityServer, Holds: "an item whose blocks a worker owes a read", Requests: true, Surface: "content", Activated: true},
''')
p = I + 'store/testdata/standing_tables.txt'
lines = set(load(p).splitlines()) | set(OLD) | {CURSOR}
out[p] = '\n'.join(sorted(lines)) + '\n'
p = I + 'store/migration_locks_test.go'
sub(p, '''		"20270102040001_refs_forms_owed_key_holds_the_rule": {
			"refs_forms_owed": {"AccessExclusiveLock"},
''', '''		"20270102040001_refs_forms_owed_key_holds_the_rule": {
			"refs_forms_owed": {"AccessExclusiveLock", "ShareLock"},
''')

# --- the functions that the migration writes again
bridge = (X / (I + 'store/migrations/20261230200104_message_bridge.up.sql')).read_text()
make = re.search(r'create function message_comments_make\(.*?\n\$\$;\n', bridge, re.S).group(0)
for name in OLD:
    make, k = re.subn(r'  insert into public\.' + name + r' \(kind, id, enqueued_at\)\n[^\n]*\n  on conflict \(kind, id\) do nothing;\n', '', make)
    assert k == 1, name
a = '''  insert into public.refs_forms_owed (kind, id, enqueued_at)
  select 'comment', o.id, o.enqueued_at from public.refs_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict (kind, id) do nothing;
'''
assert make.count(a) == 1
make = make.replace(a, '''  insert into public.refs_forms_owed (kind, id, enqueued_at, rule)
  select 'comment', o.id, o.enqueued_at, o.rule from public.refs_forms_owed o where o.kind = 'message' and o.id = any (v_ids)
  on conflict do nothing;
''').replace('create function message_comments_make', 'create or replace function public.message_comments_make')
p = I + 'store/migrations/20270102040000_refs_forms_owe_by_any_key.up.sql'
sub(p, '''create or replace function public.refs_forms_owe() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into refs_forms_owed (kind''', '''create or replace function public.refs_forms_owe() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if pg_catalog.current_setting('dispatch.mirroring', true) = 'on' then
    if new.issue_key is not null or new.artifact_id is not null then
      return null;
    end if;
  end if;
  insert into refs_forms_owed (kind''')
sub(p, 'owe a document\'s scope,\n-- and the thread of an ask that moved, in refs_forms_owed alone. 20270102040002 drops refs_grammar_owed.\n',
    'owe a document\'s scope,\n-- and the thread of an ask that moved, in refs_forms_owed alone. 20270102040002 drops refs_grammar_owed.\n'
    '-- message_comments_make hands a message\'s row of refs_forms_owed over to its comment with the rule of that row, and\n'
    '-- reads none of the queues that the files after this one drop.\n')
out[p] = out[p].rstrip('\n') + '\n\n' + make

p = I + 'api/tests/issues/projection_sql_guard_test.go'
sub(p, '''		"20261230200104_message_bridge.up.sql: insert into comments",
''', '''		"20261230200104_message_bridge.up.sql: insert into comments",
		"20270102040000_refs_forms_owe_by_any_key.up.sql: insert into comments",
''')
p = I + 'store/migrations_written_once_test.go'
sub(p, "which 20270102040001 makes wider\",", "which 20270102040001 makes wider, and the first copy of a message reads the queues that the files after this one drop\",")

p = I + 'api/tests/rest/item_row_owner_lock_test.go'
sub(p, '''		on conflict (kind, id) do update set enqueued_at = refs_forms_owed.enqueued_at
''', '''		on conflict on constraint refs_forms_owed_pkey do update set enqueued_at = refs_forms_owed.enqueued_at
''')
p = I + 'refs/owner_lock_test.go'
sub(p, '''			insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
			on conflict (kind, id) do nothing returning enqueued_at
''', '''			insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
			on conflict do nothing returning enqueued_at
''')

# --- the generated list
p = I + 'store/sqlfunctions_generated.go'
t = (ROOT / 'gen.head.go').read_text()
t = t.replace('map[string]struct{}{\n', '[]string{\n')
t = re.sub(r'^(\t"[^"]+"):\s+\{\},$', r'\1,', t, flags=re.M)
a = '\t"refs_decisions_forms_owe_inserted_comment_block_refs",\n'
assert t.count(a) == 1 and '{}' not in t.replace(a, '')
out[p] = t.replace(a, '')
for n in ('writingSQLFunctions', 'lockingSQLFunctions'):
    names = re.findall(r'"([^"]+)"', out[p].split('var ' + n)[1].split('\n}\n')[0])
    assert names == sorted(names), n

if S.exists():
    shutil.rmtree(S)
for path, text in out.items():
    assert '<<<<<<<' not in text and '>>>>>>>' not in text and '|||||||' not in text, path
    (S / path).parent.mkdir(parents=True, exist_ok=True)
    (S / path).write_text(text)
print(len(out), 'files solved')
