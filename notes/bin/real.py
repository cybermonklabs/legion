"""usage: real.py <main commit that holds #17190> <my commit>: writes the merge commit with my solution and prints it"""
import os,re,subprocess,sys,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'; S='packages/envoy/internal/dispatch/store/'
def git(*a,**k): return subprocess.run(['git','--git-dir='+G,*a],check=k.pop('check',True),capture_output=True,text=True,**k).stdout
N,M=sys.argv[1:]; L=N
t2=git('merge-tree','--write-tree','--name-only',L,M,check=False).splitlines(); tree=t2[0]; conflicts=[l for l in t2[1:t2.index('')]]
print('conflicts',conflicts,file=sys.stderr)
show=lambda rev,p: git('show',f'{rev}:{p}')
new={}
def once(t,a,b):
    assert t.count(a)==1,(a[:80],t.count(a)); return t.replace(a,b)
NAMES=['project_role_holder_marks','doc_conditional_edit_queue','ci_loss_interior_scan']
E='packages/envoy/'
def ours(t): return re.sub(r'<<<<<<< .*?\n(.*?)=======\n.*?>>>>>>> .*?\n',lambda m:m.group(1),t,flags=re.S)
t=ours(show(tree,S+'README.md'))
for l in ('Once `20270101051002_drop_doc_conditional_edit_queue` has run','locks no other table that stays','No release from the rollback floor on reads that index'): assert t.count(l)==1,l
new[S+'README.md']=t
B='docs/site/src/content/docs/dispatch/server/backfills.md'; t=show(tree,B)
m=re.search(r'A server that records each use registers that in `server_process_session_recording`.*?\nThe record of a session\'s use comes with the release that brings the fill, and the graph\'s triggers in a later one\.\n',t,re.S); assert m and m.group(0).count('\n')==2
new[B]=t.replace(m.group(0),"Each build from the rollback floor on records each session's use, and the graph's triggers come in a later release.\n")
new[E+'cmd/dispatch/twobuild_outbox_roll_test.go']=show(L,E+'cmd/dispatch/twobuild_outbox_roll_test.go')
F=E+'cmd/dispatch/outbox_stored_comments_test.go'; t=show(tree,F)
t=once(t,"`select pg_backend_pid() from pg_advisory_xact_lock($1)`, outboxMarkLock)","`select pg_backend_pid() from pg_advisory_xact_lock(`+fmt.Sprint(outboxMarkLock)+`)`, pgx.QueryExecModeSimpleProtocol)")
new[F]=once(t,"// is let go. A meaning graph that a server builds waits for blocker's transaction too, as\n// concurrent index builds wait for every older one, and is no record.\n","// is let go.\n")
F=E+'internal/dispatch/api/tests/issuestate/issue_role_holders_test.go'; t=show(L,F)
t=once(t,"again, which changes nothing: neither marks the issue's project in\n// project_role_holder_marks, and no pair it stores has daemon_proven true.","again, which changes nothing. No pair it stores has daemon_proven true.")
i=t.index('func requireNoRoleHolderMark('); j=t.index('\n}\n',i)+4; t=t[:i]+t[j:]
t,n=re.subn(r'\trequireNoRoleHolderMark\(.*\)\n','',t); assert n==3,n
new[F]=subprocess.run(['gofmt'],input=t,capture_output=True,text=True,check=True).stdout
t=show(L,S+'content_surface_test.go')
for n in NAMES[:2]: t=once(t,f'"{n}", ','')
b=show('0'*0+git('merge-base',L,M).strip(),S+'content_surface_test.go')
for line in set(b.splitlines())-set(show(M,S+'content_surface_test.go').splitlines()):
    if any(n in line for n in NAMES) and not line.startswith('\t\t{"'): t=once(t,line+'\n','')
new[S+'content_surface_test.go']=t
t=show(L,S+'sqlfunctions_generated.go'); k=[l for l in t.splitlines(True) if 'doc_conditional_edit_queue_row_security_stamp' not in l]; assert len(t.splitlines())-len(k)==1
new[S+'sqlfunctions_generated.go']=subprocess.run(['gofmt'],input=''.join(k),capture_output=True,text=True,check=True).stdout
drop=set(l.split()[0] for l in set(show(git('merge-base',L,M).strip(),S+'table_classes.txt').splitlines())-set(show(M,S+'table_classes.txt').splitlines()))
t=show(L,S+'table_classes.txt'); new[S+'table_classes.txt']=''.join(l for l in t.splitlines(True) if l.split()[0] not in drop); print('classes dropped',sorted(drop),file=sys.stderr)
t=show(tree,S+'row_security_content_test.go'); t=once(t,' doc_conditional_edit_queue',''); new[S+'row_security_content_test.go']=once(t,' project_role_holder_marks','')
t=show(tree,S+'row_security_open_role_test.go'); t=once(t,' "merge_bot_runner_events",\n\t"merge_bot_runner_events_parked", "merge_bot_staging_claims",','\n\t"merge_bot_staging_claims",'); new[S+'row_security_open_role_test.go']=t
t=show(tree,S+'request_role_first_run_test.go')
t=once(t,'&& !strings.Contains(migration.SQL, "public.dispatch_session_recorded(") {','&& !strings.Contains(migration.SQL, "public.dispatch_session_recorded(") && !strings.Contains(migration.SQL, "\\ndrop table ") {')
t=once(t,'// to lastOfOpenRole, and on no later one that names the role or a function that one of them makes.','// to lastOfOpenRole, and on no later one that names the role or a function that one of them makes, or drops a table.')
new[S+'request_role_first_run_test.go']=subprocess.run(['gofmt'],input=t,capture_output=True,text=True,check=True).stdout
env=dict(os.environ,GIT_INDEX_FILE=tempfile.mktemp(dir='/legion/scratch/tmp/fd'))
git('read-tree',tree,env=env)
for p,t in new.items():
    assert '<<<<<<<' not in t and '>>>>>>>' not in t,p
    blob=git('hash-object','-w','--stdin',input=t).strip(); git('update-index','--cacheinfo',f'100644,{blob},{p}',env=env)
assert not set(conflicts)-set(new),conflicts
out=git('write-tree',env=env).strip(); os.unlink(env['GIT_INDEX_FILE'])
c=git('commit-tree',out,'-p',M,'-p',N,'-m','scratch: the solved base merge').strip()
print(c)
open('/legion/scratch/tmp/fd/real.files','w').write('\n'.join(sorted(new))+'\n')
