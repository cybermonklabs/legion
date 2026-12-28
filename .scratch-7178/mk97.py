# next head tree of #15097: main $1 merged with $2 (its last head); resolves the three known conflicts, refuses any other
import subprocess,sys,os
os.chdir('/legion/workspaces/cybermonklabs/legion/infra-7178'); M,H=sys.argv[1:3]
sh=lambda *a,**k: subprocess.run(a,capture_output=True,text=True,**k)
r=sh('git','merge-tree','--write-tree','--name-only',M,H).stdout.split('\n'); T=r[0]; conf=[l for l in r if l.startswith('CONFLICT')]
HZ='packages/envoy/internal/dispatch/events/horizon.go'; dele=[]; takemain=[]; MD='packages/envoy/internal/dispatch/model/model.go'
# #15337: the one test that read envoybus's Go files is deleted in #15097, so its side of the hunk holds
EB='packages/envoy/envoybus/BUILD.bazel'; ourhunk=[]
for c in conf:
    if c.startswith('CONFLICT (modify/delete)') and 'go_sleeps.txt' in c: dele.append(c.split('): ')[1].split(' deleted in')[0])
    elif HZ in c: pass
    elif MD in c: takemain.append(MD)
    elif EB in c: ourhunk.append(EB)
    else: sys.exit('unknown conflict: '+c)
new=[f for f in sh('git','ls-tree','-r','--name-only',T).stdout.split('\n') if f.endswith('/go_sleeps.txt')]
main=sh('git','show',M+':'+HZ).stdout; ours=sh('git','show',H+':'+HZ).stdout
def cut(t,a,b): i=t.index(a); return t[i:t.index(b,i)]
raise_=cut(main,'// no event row takes its id any other way. RaiseIDs','// Nothing else may draw an event id')
rule="""// Nothing else may draw an event id or move the sequence. The proof also needs events to stay a
// plain table with no child or partition, and events_id_seq to keep CACHE 1, INCREMENT 1 and NO
// CYCLE. TestEventIDSequenceCachesOneValue holds CACHE 1; no test holds the rest, so review covers it
// (packages/envoy/AGENTS.md).
//
// Four writers move events_id_seq on purpose. RaiseIDs raises it to the database's clock in
// milliseconds before a server or command writes events, serialized with other raisers by an
// advisory lock and moving only upward past a 60,000 margin. The offline seed copies events with
// explicit ids and setvals events_id_seq past them
"""
head=main[:main.index('// no event row takes its id any other way. RaiseIDs')]
mid=cut(ours,'// (packages/envoy/cmd/dispatch-seed/write_events.go)','// LatestEventID reads the insert')
e='// LatestEventID reads the insert\'s currval through pg_catalog\'s own functions and draws nothing.\n'
i=main.index('// Every insert holds RowExclusiveLock'); out=head+raise_+rule+mid+e+'//\n'+main[i:]
b=sh('git','hash-object','-w','--stdin',input=out).stdout.strip()
env=dict(os.environ,GIT_INDEX_FILE=os.environ['TMPDIR']+'/w/ix97b'); sh('git','read-tree',T,env=env)
sh('git','update-index','--cacheinfo','100644,'+b+','+HZ,env=env)
REP=[('''runs both on the same rows, through copyrule.Holder. It is a
// constant so that a rule reading a statement's SQL can read it (the code-rule analyzer
// keyedwrite, internal/lint/keyedwrite).
''','''runs both on the same rows, through copyrule.Holder.
'''),('''Its one reader is copyrule.Holder, which both roads of a copy call
// (the code-rule analyzer copyrule, internal/lint/copyrule).
''','''Its one reader is copyrule.Holder, which both roads of a copy call.
''')]
def put(path,text):
    b=sh('git','hash-object','-w','--stdin',input=text).stdout.strip(); sh('git','update-index','--cacheinfo','100644,'+b+','+path,env=env)
if takemain:
    for f in takemain: put(f,sh('git','show',M+':'+f).stdout)
    done=0
    for f in [x for x in sh('git','ls-tree','-r','--name-only',M,'packages/envoy/internal/dispatch/model/').stdout.split() if x.endswith('.go')]:
        s=sh('git','show',M+':'+f).stdout; n=s
        for o,w in REP:
            if o in n: n=n.replace(o,w); done+=1
        if n!=s: put(f,n); print('comment moved to',f,file=sys.stderr)
    assert done==len(REP),done
import re
for f in ourhunk:
    t=sh('git','show',T+':'+f).stdout; n,k=re.subn(r'<<<<<<< .*?\n.*?\n=======\n(.*?)>>>>>>> .*?\n',r'\1',t,flags=re.S)
    assert k==1 and '<<<<' not in n,k
    put(f,n)
for f in set(dele+new): sh('git','update-index','--force-remove',f,env=env)
print(sh('git','write-tree',env=env).stdout.strip()); print('lists removed:',len(set(dele+new)),file=sys.stderr)
