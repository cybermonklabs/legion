"""usage: wait500.py <working copy>: each wait for a busy table is 500 ms"""
import sys
R=sys.argv[1]+'/packages/envoy/'; S=R+'internal/dispatch/store/'
def sub(p,*prs):
    t=open(p).read()
    for a,b,*n in prs:
        want=n[0] if n else 1; assert t.count(a)==want,(p,t.count(a),a[:90]); t=t.replace(a,b)
    open(p,'w').write(t)
sub(S+'migrations/20270101133002_drop_doc_conditional_edit_queue.up.sql',('waits a second at most for artifacts','waits half a second at most for artifacts'),('queues behind it for a second at most','queues behind it for half a second at most'),("lock_timeout = '1s'","lock_timeout = '500ms'"))
for f in ('20270101133003_drop_project_role_holder_marks','20270101133004_drop_repo_projects'):
    sub(f'{S}migrations/{f}.up.sql',('waits a second at most for projects','waits half a second at most for projects'),('queues behind it for a second at most','queues behind it for half a second at most'),("lock_timeout = '1s'","lock_timeout = '500ms'"))
sub(S+'README.md',('It first waits at most 1 s for the busy table alone','It first waits at most 500 ms for the busy table alone'),
 ("set local lock_timeout = '1s';\nlock table public.<busy>","set local lock_timeout = '500ms';\nlock table public.<busy>"),
 ('and a read of the busy table waits at most 1 s for each try.\n','and a read of the busy table waits at most 500 ms for each try.\nFiles that run one after another can hold back one request in turn, and then their waits add up: three of them take up to 1.5 s.\n'))
f=S+'migration_lock_forms_test.go'; t=open(f).read()
t=t.replace('const longestBusyWait = time.Second\n','const longestBusyWait = 500 * time.Millisecond\n')
out=[]
for l in t.splitlines(True):
    if l.startswith('\t\t{"a busy table, 3 s, beside'): l=l.replace('"a busy table, 3 s,','"a busy table, 1 s,').replace("'3s'","'1s'").replace('under a lock_timeout of 3s, want one above 0 and at most 1s','under a lock_timeout of 1s, want one above 0 and at most 500ms')
    elif l.startswith(('\t\t{"a busy table','\t\t{"a table that is not busy')) and "'1s'" in l: l=l.replace("'1s'","'500ms'").replace('"a busy table, 1 s,','"a busy table, 500 ms,')
    out.append(l)
t=''.join(out); assert t.count("'1s'")==1 and t.count("'500ms'")==12,(t.count("'1s'"),t.count("'500ms'")); open(f,'w').write(t)
sub(S+'drop_repo_projects_migration_test.go',('WaitingForASecondAtMost','WaitingForHalfASecondAtMost',2),('twice the second that the migration may wait','twice the half second that the migration may wait'),("lock_timeout = '2s'","lock_timeout = '1s'"),('longest > 500*time.Millisecond','longest > 250*time.Millisecond'))
sub(R+'.changes/unreleased/INFRA-10507-unused-tables-Changed-20270101-053100.yaml',('wait for that busy table for one second at most','wait for that busy table for half a second at most'),('waits behind them for about a second at most','waits behind each of them for about half a second at most'))
print('ok')
