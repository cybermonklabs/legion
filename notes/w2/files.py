d='/legion/scratch/tmp/fd/w2/'
t=open(d+'n/row_security_edit_queue.go').read(); head=t[t.index('const editQueueKeysEndHead = `')+len('const editQueueKeysEndHead = `'):]; head=head[:head.index('`\n')]
open(d+'mig/20270103090000_key_fill_leaves_edit_queue.up.sql','w').write(head+open(d+'propagate.sql').read())
open(d+'mig/20270103090001_drop_doc_conditional_edit_queue.up.sql','w').write('''-- 20270103090001_drop_doc_conditional_edit_queue.up.sql
--
-- The table points to artifacts, so its drop takes ACCESS EXCLUSIVE on artifacts too, for a catalog-only change. At each
-- try the migration first waits half a second at most for artifacts alone, and then does not wait for the table that goes. So a
-- read or save of a document queues behind it for half a second at most, and the runner tries again where another transaction
-- holds either.
--
-- No .down.sql: no release at or above the rollback floor uses the table, and it holds nothing once no server of an older
-- release waits in it.
set local lock_timeout = '500ms';
lock table public.artifacts in access exclusive mode;
lock table public.doc_conditional_edit_queue in access exclusive mode nowait;
-- legion-envoy-v71.1.0 stopped using doc_conditional_edit_queue.
-- squawk-ignore ban-drop-table
drop table public.doc_conditional_edit_queue;
-- squawk-ignore ban-drop-function
drop function public.doc_conditional_edit_queue_row_security_stamp();
''')
for n,t,what,ver in (('20270103090002','merge_bot_tree_checks','The merge bot took its choice which jobs to run from this table.','legion-envoy-v90.0.0'),('20270103090003','github_read_claims','duty_holds says now which reading of a file at GitHub runs.','legion-envoy-v91.0.0')):
    open(d+f'mig/{n}_drop_{t}.up.sql','w').write(f'''-- {n}_drop_{t}.up.sql
--
-- {what}
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '3s';
-- {ver} stopped using {t}.
-- squawk-ignore ban-drop-table
drop table public.{t};
''')
open(d+'mig/20270103090004_key_fill_forgets_role_holder_marks.up.sql','w').write('''-- 20270103090004_key_fill_forgets_role_holder_marks.up.sql
--
-- 20270101142003 dropped project_role_holder_marks. No server of the release before walks it, so none adds the row again.
--
-- No .down.sql: no release at or above the rollback floor walks the table.
delete from public.key_fills where table_name = 'project_role_holder_marks';
''')
