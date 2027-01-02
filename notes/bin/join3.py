"""usage: join3.py <git dir> <merge tree with markers> <out dir> <last version before mine>; the version with #20938 x the version with #20947"""
import re,subprocess,sys,os
G,T,W,LAST=sys.argv[1:]
E='packages/envoy/'; S=E+'internal/dispatch/store/'
os.makedirs(W,exist_ok=True)
def show(p): return subprocess.run(['git','--git-dir='+G,'show',f'{T}:{p}'],check=True,capture_output=True).stdout.decode()
out={}
def put(p,t):
    assert '<<<<<<<' not in t and '>>>>>>>' not in t,p
    out[p]=t
def sides(t,pick,n):
    t,k=re.subn(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',lambda m:pick(m.group(1),m.group(2)),t,flags=re.S); assert k==n,k; return t
def rep(t,a,b,n=1):
    assert t.count(a)==n,(t.count(a),a[:90]); return t.replace(a,b)
def seed(a,b):
    assert a=='func plannedEdges(plan *seedPlan) []string {\n' and b.count('\nfunc ')==4; return a
p=E+'cmd/dispatch-seed/seed_test.go'; put(p,sides(show(p),seed,1))
def grants(a,b):
    a=a.rstrip('\n').split('\n'); b=b.rstrip('\n').split('\n'); assert len(a)==3 and len(b)==1 and 'grant select on' in a[2] and 'grant select on' in b[0]
    return '\n'.join(a[:2]+b)+'\n'
p=E+'internal/dispatch/readiness/native_attempt_keys_upgrade_test.go'; put(p,sides(show(p),grants,1))
def files(a,b):
    if 'matchContentMigration' in a: return b.split('\n',1)[0]+'\n'
    assert 'contentStampsAlone.Step, contentPolicies.Step' in b; return b.replace('contentStampsAlone.Step, ','')
p=S+'row_security_materialize_test.go'; put(p,sides(show(p),files,2))
START=[]
def renderers(a,b):
    if a=='':
        m=re.search(r'var functionStart = [^\n]*\n',b); START.append(m.group(0)); return ''
    assert 'beforeDirectPosts(RowSecurityClasses).comment' in b
    return rep(a,'return RowSecurityClasses.','return beforeDirectPosts(RowSecurityClasses).')
p=S+'row_security_migrations.go'; put(p,sides(show(p),renderers,2))
p=S+'row_security_direct_posts_migrations.go'; put(p,rep(show(p),'// functionsOf splits rendered SQL',START[0]+'\n// functionsOf splits rendered SQL'))
p=S+'row_security_triggers_test.go'; put(p,rep(sides(show(p),lambda a,b:a,1),'const lastWithTheEditQueue = 20270101125500','const lastWithTheEditQueue = '+LAST))
p=S+'testdata/lock_form_migrations.txt'; put(p,sides(show(p),lambda a,b:a,1))
with open(W+'/edits.tsv','w') as f:
    for i,(p,t) in enumerate(sorted(out.items())):
        q=f'{W}/f{i:02d}'+os.path.splitext(p)[1]; open(q,'w').write(t); f.write(f'{p}\t{q}\n')
    f.write(S+'version_form_migrations_lock_test.go\t-\n')
print(len(out),'files')
