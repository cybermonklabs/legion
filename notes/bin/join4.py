"""usage: join4.py <git dir> <merge tree with markers> <out dir>; the joined version x #20947's head, which holds #20938"""
import re,subprocess,sys,os
G,T,W=sys.argv[1:]
os.makedirs(W,exist_ok=True)
E='packages/envoy/'; S=E+'internal/dispatch/store/'
show=lambda p: subprocess.run(['git','--git-dir='+G,'show',f'{T}:{p}'],check=True,capture_output=True).stdout.decode()
def sides(t,pick): return re.sub(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',lambda m:pick(m.group(1),m.group(2)),t,flags=re.S)
def pins(a,b):
    a,b=a.split('\n'),b.split('\n'); assert a[1].startswith('ROLLBACK_FLOOR_COMMIT=8651a9fd') and b[0].startswith('PREVIOUS_RELEASE_COMMIT='); return b[0]+'\n'+a[1]+'\n'
with open(W+'/edits.tsv','w') as f:
    for i,(p,k) in enumerate([(E+'internal/dispatch/readiness/native_attempt_keys_upgrade_test.go',None),(S+'row_security_materialize_test.go',None),(S+'row_security_migrations.go',None),(E+'scripts/dispatch-build-pins.txt',pins)]):
        t=sides(show(p),k or (lambda a,b:b)); assert '<<<<' not in t and '>>>>' not in t
        q=f'{W}/f{i}'+os.path.splitext(p)[1]; open(q,'w').write(t); f.write(f'{p}\t{q}\n')
