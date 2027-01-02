"""usage: renumber.py <working copy>: the five migrations get numbers above 20270101125500"""
import os,sys
W=sys.argv[1]+'/packages/envoy/internal/dispatch/store/'
M={'20270101051001_key_fill_leaves_two_tables':'20270101133001','20270101051002_drop_doc_conditional_edit_queue':'20270101133002','20270101051003_drop_project_role_holder_marks':'20270101133003','20270101051004_drop_repo_projects':'20270101133004','20270101051006_drop_unused_event_tables':'20270101133006'}
def sub(f):
    t=open(W+f).read(); n=sum(t.count(s[:14]) for s in M)
    for s,v in M.items(): t=t.replace(s[:14],v)
    assert '202701010510' not in t,f; open(W+f,'w').write(t); return n
for s,v in M.items(): os.rename(f'{W}migrations/{s}.up.sql',f'{W}migrations/{v}{s[14:]}.up.sql'); print(sub(f'migrations/{v}{s[14:]}.up.sql'),v)
for f in ('README.md','drop_repo_projects_migration_test.go','migration_locks_test.go','testdata/lock_form_migrations.txt','row_security_edit_queue.go','row_security_materialize_test.go'): print(sub(f),f)
