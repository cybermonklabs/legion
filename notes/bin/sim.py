"""usage: sim.py <main commit> <17190 head> <my commit>: writes the scratch merge commit and prints it"""
import os,re,subprocess,sys,tempfile
G='/legion/repos/github.com/cybermonklabs/legion/.git'; S='packages/envoy/internal/dispatch/store/'
def git(*a,**k): return subprocess.run(['git','--git-dir='+G,*a],check=k.pop('check',True),capture_output=True,text=True,**k).stdout
N,T,M=sys.argv[1:]
t1=git('merge-tree','--write-tree',N,T).splitlines()[0]
L=git('commit-tree',t1,'-p',N,'-m','first').strip()
t2=git('merge-tree','--write-tree','--name-only',L,M,check=False).splitlines(); tree=t2[0]; conflicts=[l for l in t2[1:t2.index('')]]
print('conflicts',conflicts,file=sys.stderr)
show=lambda rev,p: git('show',f'{rev}:{p}')
new={}
def once(t,a,b):
    assert t.count(a)==1,(a[:80],t.count(a)); return t.replace(a,b)
NAMES=['project_role_holder_marks','doc_conditional_edit_queue','ci_loss_interior_scan']
t=show(tree,S+'README.md')
m=re.search(r'<<<<<<< .*?\n(.*?)=======\n(.*?)>>>>>>> .*?\n',t,re.S); ours,mine=m.groups()
i=ours.index('The fill and the triggers also need'); new[S+'README.md']=t[:m.start()]+mine+ours[i:]+t[m.end():]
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
c=git('commit-tree',out,'-p',N,'-p',T,'-p',M,'-m','chore(dispatch): scratch merge of main, #17190 and #20221, not for merge (INFRA-10507)').strip()
print(c)
