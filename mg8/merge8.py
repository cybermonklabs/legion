import os,re,subprocess,sys
T,M,H=sys.argv[1:4]; R='mg8/r/'; P='packages/envoy/internal/dispatch/'; V='packages/contracts/schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fprojects%2F%7Bkey%7D%2F'; E='%2F%7Bowner%7D%2F%7Brepo%7D.json'
def show(c,p): return subprocess.run(['git','show',c+':'+p],check=True,capture_output=True,text=True).stdout
def put(p,s): os.makedirs(os.path.dirname(R+p),exist_ok=True); open(R+p,'w').write(s)
HUNK=re.compile(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',re.S)
def one(p,f):
    s,n=HUNK.subn(lambda m:f(m[1],m[2]),show(T,p)); assert n==1,(p,n); put(p,s)
ARCH,SPECJ=V+'architecture-sources'+E,V+'spec-sources'+E
ISSUE='packages/envoy-client/src/__tests__/dispatch-issue-reads.test.ts'; LW=P+'events/lock_waits_test.go'; LF=P+'store/testdata/lock_form_migrations.txt'
GONE=[SPECJ,P+'api/checks/spec_source.go',P+'api/checks/route_api_v2_projects_{key}_spec-sources_{owner}_{repo}+put.go']
known={ARCH,ISSUE,LW,LF,*GONE}; got={l for l in open('mg8/conflicts').read().split('\n') if l}
assert got==known,got^known
put(ISSUE,show(M,ISSUE))
def desc(a,b):
    old='the branch an enabled source already has'; new='the branch a source already has'
    assert b.count(old)==1 and old not in a and new in a,(a,b); return b.replace(old,new)
one(ARCH,desc)
def comment(a,b):
    assert a.count('(api/issues/decisions.go WriteDecisionKeep)')==1 and 'issuekit/decisions.go' in b
    return ("// another writer of the owner holds it to its commit. Request writers append so: a project's\n"
            "// architecture sources (api/checks/architecture_source.go), a decision's keep on its issue\n"
            "// (api/issues/issuekit/decisions.go WriteDecisionKeep), and the architecture importer's synced and\n"
            "// failed events (architecture/importer.go) (storetest.RequireLockWaitsPastTheRolesDefault).\n")
one(LW,comment)
one(LF,lambda a,b:''.join(sorted((a+b).splitlines(True))))
open('mg8/gone','w').write('\n'.join(GONE)+'\n')
