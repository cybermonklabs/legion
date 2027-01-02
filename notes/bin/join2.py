"""usage: join2.py <git dir> <merge tree with markers> <out dir>; my head with #20938"""
import re,subprocess,sys,os
G,T,W=sys.argv[1:]
S='packages/envoy/internal/dispatch/store/'
os.makedirs(W,exist_ok=True)
def show(p): return subprocess.run(['git','--git-dir='+G,'show',f'{T}:{p}'],check=True,capture_output=True).stdout.decode()
out={}
def put(p,t):
    assert '<<<<<<<' not in t and '>>>>>>>' not in t,p
    out[p]=t
def sides(t,pick):
    return re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',lambda m:pick(m.group(1),m.group(2)),t,flags=re.S)
def rep(t,a,b,n=1):
    assert t.count(a)==n,(t.count(a),a[:90]); return t.replace(a,b)
def empty(a,b):
    assert b=='',b[:80]; return b
for p in ['bazel/casecap/fragments/'+S+'store_test.tsv','bazel/test-case-exceptions.tsv',S+'row_security_migrations.go']: put(p,sides(show(p),empty))
def readme(a,b):
    a,last=a.rstrip('\n').rsplit('\n',1); assert last.startswith('Many functions go into a file of their own')
    first,many=b.rstrip('\n').split('\n'); assert many.startswith('Many functions') and first.startswith('A migration that stops the reads')
    return a+'\n'+many+'\n'
p=S+'README.md'; put(p,sides(show(p),readme))
def forms(a,b):
    if a.startswith('//'):
        return '// triggers, the foreign keys that point to it and a view\'s definition. Rights are left out: a grant takes no lock on the relation.\n'
    assert "k.contype = 'f'))\n" in a and 'pg_get_viewdef(c.oid) end)' in b
    return a.replace("k.contype = 'f'))\n","k.contype = 'f'),\n")+b
p=S+'migration_lock_forms_test.go'; put(p,sides(show(p),forms))
p=S+'migration_locks_test.go'; put(p,sides(show(p),lambda a,b:a+b))
def leaves(a,b):
    assert b==''
    m=re.search(r'\tleaves, err := .*?leaves\)\n',a,re.S); return m.group(0)
p=S+'row_security_materialize_test.go'; put(p,sides(show(p),leaves))
def pins(a,b):
    a=a.split('\n'); assert a[0].startswith('BASE_COMMIT=') and a[1].startswith('ROLLBACK_FLOOR_COMMIT=8651a9fd'); return a[1]+'\n'
p='packages/envoy/scripts/dispatch-build-pins.txt'; put(p,sides(show(p),pins))
p=S+'row_security_triggers_test.go'
put(p,rep(show(p),'const lastWithTheEditQueue = 20270101125500\n\nfunc TestTheOnePlanFilesPassOverAStampThatAServerDropped(t *testing.T) {\n\tt.Parallel()\n','func TestTheOnePlanFilesPassOverAStampThatAServerDropped(t *testing.T) {\n\tt.Parallel()\n\tconst lastWithTheEditQueue = 20270101125500\n'))
with open(W+'/edits.tsv','w') as f:
    for i,(p,t) in enumerate(sorted(out.items())):
        q=f'{W}/f{i:02d}'+os.path.splitext(p)[1]; open(q,'w').write(t); f.write(f'{p}\t{q}\n')
    f.write(S+'session_tuples_migration_test.go\t-\n')
print(len(out),'files')
