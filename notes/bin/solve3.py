"""usage: solve3.py <main> <head> <working copy>: writes the solved files of the third merge into the working copy"""
import re,subprocess,sys
G='/legion/repos/github.com/cybermonklabs/legion/.git'; S='packages/envoy/internal/dispatch/store/'
def git(*a,c=True): return subprocess.run(['git','--git-dir='+G,*a],check=c,capture_output=True,text=True).stdout
N,H,W=sys.argv[1:]
out=git('merge-tree','--write-tree','--name-only',N,H,c=False).splitlines(); T=out[0]; conf=out[1:out.index('')]
assert sorted(conf)==[S+f for f in ('migration_locks_test.go','request_role_first_run_test.go','row_security_classes.go')],conf
show=lambda r,f: git('show',f'{r}:{S}{f}')
H1=re.compile(r'<<<<<<< .*?\n(.*?)=======\n(.*?)>>>>>>> .*?\n',re.S)
def one(t,f):
    assert len(H1.findall(t))==1; return H1.sub(lambda m:f(*m.groups()),t)
DROP=['repo_projects','project_role_holder_marks','doc_conditional_edit_queue','ci_loss_interior_scan','merge_bot_runner_events','merge_bot_runner_events_parked','merge_bot_runner_event_positions','merge_bot_runner_event_failures']
new={}
new['migration_locks_test.go']=one(show(T,'migration_locks_test.go'),lambda a,b:a+'\t\t},\n'+b)
new['request_role_first_run_test.go']=show(N,'request_role_first_run_test.go')
gone=('"pull_request_attribution_moves"','"pull_request_reads_owed"')
def classes(a,b):
    keep=[l for l in b.splitlines(True) if not l.strip().startswith(gone)]; assert len(b.splitlines())-len(keep)==2
    norm=lambda s:[re.sub(r'\s+',' ',l.replace('Parents: from{repositoryOf}','OfRepository: true')).strip() for l in s.splitlines()]
    assert norm(a)==norm(''.join(keep)),'the two sides differ in more than the repository form'
    return ''.join(keep)
t=one(show(T,'row_security_classes.go'),classes); assert 'repositoryOf' not in t
new['row_security_classes.go']=subprocess.run(['gofmt'],input=t,capture_output=True,text=True,check=True).stdout
t=show(T,'table_statements.txt').splitlines(True); keep=[l for l in t if l.split(' ')[0] not in DROP]; assert len(t)-len(keep)==8,len(t)-len(keep)
new['table_statements.txt']=''.join(keep); assert not any(d in new['table_statements.txt'] for d in DROP)
for f,s in new.items():
    assert '<<<<<<<' not in s and '>>>>>>>' not in s; open(f'{W}/{S}{f}','w').write(s)
print(T,*new)
