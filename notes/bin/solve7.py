"""usage: solve7.py <dir>: the six conflicts of 6ea09b18 with main 93d9273b, and the one-plan test before the drop"""
import re,sys
R=sys.argv[1]+'/'; S='packages/envoy/internal/dispatch/store/'
C=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def conflict(p,f):
    t=open(R+p).read(); assert len(C.findall(t))==1,p
    t=C.sub(lambda m:f(m[1],m[2]),t); assert '<<<<<<<' not in t and '>>>>>>>' not in t; open(R+p,'w').write(t)
D='docs/site/src/content/docs/dispatch/'
def running(a,b):
    assert a==''; l=b.splitlines(True); assert l[0].startswith('A server of a release before `legion-envoy-v66.1.0`') and 'legion#16183' in l[1] and len(l)==8; return ''.join(l[2:])
conflict(D+'running-dispatch.md',running)
def processes(a,b):
    l=b.splitlines(True)[-1]; assert 'legion#19560' in l; return a+l
conflict(D+'server/processes.md',processes)
def reset(a,b):
    l=b.splitlines(True); assert a=='' and len(l)==5 and all('merge_bot_runner_event' in x for x in l[:4]); return l[4]
conflict('packages/dispatch/e2e/reset.ts',reset)
conflict(S+'key_fill_start_pause_test.go',lambda a,b:b)
conflict(S+'migration_locks_test.go',lambda a,b:a+'\t\t},\n'+b)
def classes(a,b):
    n=b.replace('Parents: from{repositoryOf}','OfRepository: true'); assert set(a.splitlines())<=set(n.splitlines()) and len(n.splitlines())==len(a.splitlines())+2; return n
conflict(S+'row_security_classes.go',classes)
p=R+S+'row_security_triggers_test.go'; t=open(p).read(); i=t.index('func TestTheOnePlanFilesPassOverAStampThatAServerDropped'); a='\tdatabase := openTestStore(t)\n'; j=t.index(a,i); assert j-i<200
t=t[:j]+'\tconst lastWithTheEditQueue = 20270101125500\n\tdatabase := openMigratedTestStore(t, lastWithTheEditQueue)\n'+t[j+len(a):]; open(p,'w').write(t)
print('solved')
