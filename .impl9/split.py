import collections,re
L=[l.split() for l in open('/tmp/q.txt') if l.startswith('LABEL')]
lab=[(l[-1],l[1]) for l in L]
pk=collections.Counter(a.split(':')[0].replace('//packages/envoy/internal/dispatch/','') for a,_ in lab)
print(dict(pk.most_common())); print(collections.Counter(k for _,k in lab))
two=[a for a,_ in lab if re.search('twobuild|two_build|previous|release_one|successor|replay|_one_answer|store_census',a) and 'cmd/dispatch:' in a]
two=[a for a in two]; print('two',len(two),[t.split(':')[1] for t in two][:80])
ctl=[a for a,_ in lab if ':control_' in a]; print('control',len(ctl))
rest=[a for a,_ in lab if a not in two]
def grp(a):
    p=a.split(':')[0]
    if p.endswith('/store') or p.endswith('/docs') : return 'k1'
    if p.endswith('cmd/dispatch'): return 'k2'
    if '/api/tests/' in p:
        n=p.rsplit('/',1)[1]
        return {'rest':'k4','documents':'k4','search':'k5','sight':'k5','writes':'k5','issuestate':'k5'}.get(n,'k6')
    return 'k3'
g=collections.defaultdict(list)
for a in rest: g[grp(a)].append(a)
g['k7']=two
for k in sorted(g): open(f'/legion/scratch/tmp/impl9/{k}.lab','w').write('\n'.join(g[k])+'\n'); print(k,len(g[k]))
