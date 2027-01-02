"""usage: join5.py <git dir> <merge tree with markers> <their head> <out dir>; the joined version without #20938"""
import re,subprocess,sys,os
G,T,H,W=sys.argv[1:]; S='packages/envoy/internal/dispatch/store/'; os.makedirs(W,exist_ok=True)
show=lambda t,p: subprocess.run(['git','--git-dir='+G,'show',f'{t}:{p}'],check=True,capture_output=True).stdout.decode()
def forms(m):
    a,b=m.group(1),m.group(2)
    if a.startswith('//'): return '// triggers, the foreign keys that point to it and a view\'s definition. Rights are left out: a grant takes no lock on the relation.\n'
    assert "k.contype = 'f'))\n" in a and 'pg_get_viewdef(c.oid) end)' in b
    return a.replace("k.contype = 'f'))\n","k.contype = 'f'),\n")+b
p1=S+'migration_lock_forms_test.go'; t,n=re.subn(r'<<<<<<< [^\n]*\n(.*?)=======\n(.*?)>>>>>>> [^\n]*\n',forms,show(T,p1),flags=re.S); assert n==2
p2=S+'testdata/lock_form_migrations.txt'; mine=[l for l in show(T,p2).splitlines() if not l.startswith('#')]; theirs=show(H,p2).splitlines()
head=[l for l in theirs if l.startswith('#')]; assert set(l for l in theirs if not l.startswith('#'))<=set(mine) and len(mine)==len(set(mine))
print('added to their list:',sorted(set(mine)-set(theirs)))
with open(W+'/edits.tsv','w') as f:
    for i,(p,x) in enumerate([(p1,t),(p2,'\n'.join(head+sorted(mine))+'\n')]):
        q=f'{W}/f{i}'+os.path.splitext(p)[1]; open(q,'w').write(x); f.write(f'{p}\t{q}\n')
