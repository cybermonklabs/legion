# w2g5.py <merged tree with conflicts> <join>: writes the resolved files of the deletions into w2y/, over the train's group
import os, re, subprocess, sys
T, J = sys.argv[1:3]
R = '/legion/scratch/tmp/impl9/'
S = 'packages/envoy/internal/dispatch/store/'
LEAVE = '20270103090000_unused_tables_leave_the_key_fill'
NEW = {'20270102060003': '20270103090100', '20270102060004': '20270103090200', '20270102060005': '20270103090300', '20270102060006': '20270103090400'}
def show(rev, p): return subprocess.run(['git', 'show', f'{rev}:{p}'], check=True, capture_output=True, text=True, cwd=R + 'clone').stdout
def put(p, t):
    assert '<<<<<<<' not in t and '>>>>>>>' not in t, p
    f = R + 'w2y/' + p; os.makedirs(os.path.dirname(f), exist_ok=True); open(f, 'w').write(t)
def one(t, a, b):
    assert t.count(a) == 1, (t.count(a), a[:120]); return t.replace(a, b)
def theirs(t): return re.sub(r'<<<<<<< [0-9a-f]+\n.*?=======\n(.*?)>>>>>>> [0-9a-f]+\n', r'\1', t, flags=re.S)
def without(t, *starts):
    for s in starts:
        t, n = re.subn(r'(?m)^\t"' + re.escape(s) + r'":.*\n', '', t); assert n == 1, (s, n)
    return t

p = S + 'row_security_below_comment_test.go'; put(p, without(theirs(show(T, p)), 'comment_fallback_copies'))
p = S + 'row_security_classes.go'; put(p, without(theirs(show(T, p)), 'anchor_artifact_spelling_fill'))
for p in ('row_security_comment_acts_migrations.go', 'row_security_reply_previews_migrations.go'): put(S + p, show(J, S + p))

p = S + 'row_security_migrations.go'; t = show(J, p)
m = re.search(r'(?ms)^var droppedTables = RowSecurityList\{\n(.*?)^\}\n', t)
held = m.group(1).splitlines()
held += ['\t"anchor_artifact_spelling_fill": {Class: RowSecurityServer, Holds: "how many comments and asks of all projects a fill rewrote"},',
 '\t"meaning_vectors_stale_sweep": {Class: RowSecurityServer, Holds: "the item that a sweep reached"},',
 '\t"outbox_role_undelivered_notes": {Class: RowSecurityServer, Holds: "an event, its issue and its role, until a notice names it"},',
 '\t"server_process_session_recording": {Class: RowSecurityServer, Holds: "a server process, and whether it records who uses a session", Surface: "content", Activated: true},',
 '\t"comment_fallback_copies": droppedFallbackCopies(),',
 '\t"event_write_ids": {Class: RowSecurityProject, Parents: from{issueOf("issue_key")}, Surface: "content", Activated: true, GeneratorMarks: GeneratorMarks{onePlan: true, primaryKeyRead: true}, Leaving: unusedTablesLeave},']
held = sorted(set(held), key=lambda l: l.split('"')[1])
new = 'const unusedTablesLeave = "' + LEAVE + '"\n\nvar droppedTables = RowSecurityList{\n' + '\n'.join(held) + '\n}\n' + '''
func droppedFallbackCopies() RowSecurityTable {
	table := RowSecurityTable{
		Class: RowSecurityProject, Parents: from{commentOf("comment_id")}, Surface: "content", Activated: true,
		GeneratorMarks: GeneratorMarks{onePlan: true, primaryKeyRead: true}, Leaving: unusedTablesLeave,
	}
	keepEntryBeforeDirectPosts("comment_fallback_copies", table)
	table.takeKeysOfComment("comment_fallback_copies")
	return table
}
'''
put(p, t[:m.start()] + new + t[m.end():])

p = S + 'row_security_direct_posts_migrations.go'; t = show(T, p)
t = one(t, '''// standingContentTables leaves out the tables that an earlier file drops.''', '''// standingContentTables leaves out the tables that an earlier file drops. One that left the key fill first stood until then.''')
put(p, one(t, '''		_, dropped := droppedTables[name]
		return dropped
''', '''		table, dropped := droppedTables[name]
		return dropped && table.Leaving == ""
'''))

p = S + 'row_security_materialize_test.go'; t = show(T, p)
put(p, one(t, '		"20270102060002_comments_pass_no_keys_to_fallback_copies": RowSecurityFallbackCopiesGoneSQL,\n', ''))

p = S + 'testdata/lock_form_migrations.txt'; t = show(T, p)
t = re.sub(r'<<<<<<< [0-9a-f]+\n(.*?)=======\n(.*?)>>>>>>> [0-9a-f]+\n', r'\2\1', t, flags=re.S)
for a, b in NEW.items(): t = one(t, a, b)
put(p, t)
p = S + 'drop_event_write_ids_migration_test.go'; put(p, one(show(T, p), '20270102060004', NEW['20270102060004']))

W = subprocess.run(['git', 'ls-tree', '--name-only', T, S + 'migrations/'], check=True, capture_output=True, text=True, cwd=R + 'clone').stdout.split()
gone = []
for f in W:
    v = os.path.basename(f)[:14]
    if v in ('20270102060001', '20270102060002'): gone.append(f)
    if v in NEW:
        gone.append(f); t = open(R + 'w2_f3.sql').read() if v == '20270102060003' else show(T, f)
        for table in ('comment_fallback_copies', 'event_write_ids'):
            if f.endswith(f'_drop_{table}.up.sql'):
                t = one(t, f'drop function public.{table}_row_security_stamp();\n', f"drop function public.{table}_row_security_stamp();\n-- No release knows the table's row in key_fills from here on, so none would end it once a restore had opened it.\ndelete from public.key_fills where table_name = '{table}';\n")
        put(S + 'migrations/' + NEW[v] + os.path.basename(f)[14:], t)
gone.append('packages/envoy/internal/dispatch/processes/earlier_release_facts_test.go')
open(R + 'w2y.gone', 'w').write('\n'.join(gone) + '\n')
print('\n'.join(gone))
