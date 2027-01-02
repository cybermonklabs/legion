import subprocess,sys,re
g=['git','--git-dir='+sys.argv[1]]; T,N=sys.argv[2:4]; S='packages/envoy/internal/dispatch/store/'
def show(c,p): return subprocess.run(g+['show',c+':'+p],stdout=subprocess.PIPE,check=True).stdout.decode()
def put(p,s):
    assert '<<<<<<< ' not in s and '>>>>>>> ' not in s,p
    b=p.split('/')[-1]; open('m26/'+b,'w').write(s); out.append(p+'\t'+'m26/'+b)
out=[]
def sides(s,pick):
    return re.sub(r'(?ms)^<<<<<<< [^\n]*\n(.*?)^=======\n(.*?)^>>>>>>> [^\n]*\n',lambda m:pick(m.group(1),m.group(2)),s)
theirs=lambda a,b:b
both=lambda a,b:a+b
p='docs/site/src/content/docs/dispatch/server/processes.md'; s=sides(show(T,p),theirs); print('processes as main:',s==show(N,p)); put(p,s)
p=S+'README.md'; put(p,sides(show(T,p),both))
for f in ('meaning_vectors_graph_keepout_test.go','retired_indexes_hooks_test.go','retired_indexes_test.go'):
    p=S+f; s=sides(show(T,p),theirs); m=show(N,p); print(f,'as main:',s==m); put(p,m)
p=S+'retired_indexes.go'; put(p,sides(show(T,p),lambda a,b:a+'}, {\n'+b))
p=S+'row_keys_test.go'; put(p,sides(show(T,p),theirs))
p=S+'row_security_classes.go'; s=sides(show(T,p),lambda a,b:b.replace('Parents: from{repositoryOf}','OfRepository: true')); assert 'repositoryOf' not in s; put(p,s)
p=S+'testdata/lock_form_migrations.txt'; s=sides(show(T,p),both); l=s.splitlines(); print('sorted:',l==sorted(l)); put(p,s)
open('e26.tsv','w').write('\n'.join(out)+'\n')
