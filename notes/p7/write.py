# usage: write.py <main.sql> <rq.sql>; writes the migrations of part (7) into p7/sql from the newest function definitions
import re,sys,os
D='/legion/scratch/tmp/fd/p7/'; os.makedirs(D+'sql',exist_ok=True)
def f(t): return dict((m[1],m[2].strip()) for m in re.finditer(r'-- ## (\w+) [^\n]*\n(.*?)(?=\n-- ## |\Z)',t,re.S))
a=f(open(D+sys.argv[1]).read()); b=f(open(D+sys.argv[2]).read())
def head(s): return re.sub(r'^create (or replace )?function (public\.)?','create or replace function public.',s,flags=re.I)
KEY='on conflict on constraint refs_forms_owed_pkey'
# message_comments_make: one queue, and the rule goes with the row
m=head(a['message_comments_make'])
ins=re.compile(r'  insert into public\.(\w+) \(kind, id, enqueued_at\)\n  select \'comment\', o\.id, o\.enqueued_at from public\.\1 o where o\.kind = \'message\' and o\.id = any \(v_ids\)\n  on conflict \(kind, id\) do nothing;\n')
names=[x[1] for x in ins.finditer(m)]; assert len(names)==9 and 'refs_forms_owed' in names,names
m=ins.sub(lambda x: '' if x[1]!='refs_forms_owed' else f"  insert into public.refs_forms_owed (kind, id, enqueued_at, rule)\n  select 'comment', o.id, o.enqueued_at, o.rule from public.refs_forms_owed o where o.kind = 'message' and o.id = any (v_ids)\n  {KEY} do nothing;\n",m)
assert '(kind, id)' not in m
old=[n for n in names if n!='refs_forms_owed']
open(D+'sql/20270103100000_message_comments_make_one_queue.up.sql','w').write('''-- message_comments_make copies what a message is owed in refs_forms_owed alone, with its rule. The eight queues before it go
-- in the files after this one.
--
-- It names the key of refs_forms_owed by its constraint, so it holds before and after 20270103100002 changes the key.
--
-- No .down.sql: the definition before this one writes tables that the next files drop.
'''+m+'\n')
fn=['refs_forms_owe','refs_forms_owe_version','refs_forms_owe_deleted','refs_forms_owe_deleted_block_refs','refs_forms_owe_deleted_comment_block_refs','refs_forms_owe_deleted_ask_block_refs','refs_forms_owe_deleted_message_block_refs','document_blocks_owe_asks_added','document_blocks_owe_asks_gone','document_blocks_owe_asks_moved']
out=[]
for k in fn:
    s=head(a[k]); assert s.count('on conflict (kind, id)')==1,k
    out.append(s.replace('on conflict (kind, id)',KEY))
for k in ['refs_grammar_owe_version','refs_grammar_owe_ask_scope']:
    s=head(b[k]); n=len(re.findall(r'  insert into refs_grammar_owed.*?;\n',s,re.S)); assert n==1,(k,n)
    s=re.sub(r'  insert into refs_grammar_owed.*?;\n','',s,flags=re.S); assert s.count(KEY)==1 and 'refs_grammar_owed' not in s
    out.append(s)
open(D+'sql/20270103100001_refs_forms_owed_functions_name_the_key.up.sql','w').write('''-- Each function that owes a text in refs_forms_owed names the key of the table by its constraint, so it holds before and after
-- 20270103100002 changes the key. refs_grammar_owe_version and refs_grammar_owe_ask_scope owe a changed scope in
-- refs_forms_owed alone: no build from the rollback floor on reads refs_grammar_owed.
--
-- No .down.sql: both definitions work for the release before this one.
'''+'\n\n'.join(out)+'\n')
open(D+'sql/20270103100002_refs_forms_owed_key_holds_rule.up.sql','w').write('''-- A text can be owed by more than one rule at a time: a build settles only the rows of a rule that it knows, so the row of a
-- later rule must not take the place of the row that this build reads.
--
-- Each write of a text writes refs_forms_owed and waits behind this file's lock, so one try waits a quarter of a second at
-- most, and the runner tries again. The table is a queue that is empty most of the time, so its new index takes no longer.
set local lock_timeout = '250ms';
-- squawk-ignore ban-drop-constraint, adding-serial-primary-key-field
alter table public.refs_forms_owed
  drop constraint refs_forms_owed_pkey,
  add constraint refs_forms_owed_pkey primary key (kind, id, rule);
''')
extra={'refs_decisions_forms_owed':'''-- No trigger runs this function since 20270101050004.
-- squawk-ignore ban-drop-function
drop function public.refs_decisions_forms_owe_inserted_comment_block_refs();
'''}
for i,t in enumerate(sorted(old)+['refs_one_source_seed_cursor']):
    what='the place that the seed of refs_one_source_seed_owed had reached' if t.endswith('cursor') else 'a queue of texts to index again'
    rows='' if t.endswith('cursor') else ' Each row was copied into refs_forms_owed by\n-- 20270101050002, and each newer one went to both.'
    open(D+f'sql/202701031000{3+i:02d}_drop_{t}.up.sql','w').write(f'''-- Drops {what}. No program reads it.{rows}
--
-- No .down.sql: no release at or above the rollback floor reads the table.
set local lock_timeout = '3s';

{extra.get(t,'')}-- vX.Y.Z stopped using {t}.
-- squawk-ignore ban-drop-table
drop table public.{t};
''')
