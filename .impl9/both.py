import os,collections
os.chdir('/legion/scratch/tmp/impl9')
d=lambda f:{os.path.dirname(l.strip()) for l in open(f)}
both={'//'+x for x in d('g5.files')&d('h.files')}
rd=lambda n:[l.strip() for l in open(n) if l.strip()]
have=set(rd('j1x.lab'))|set(rd('j2x.lab'))
c=collections.Counter(); out=[]
for i in range(1,8):
    for l in rd(f'k{i}.lab'):
        p=l.split(':')[0]
        if p in both and l not in have and i!=7: out.append(l); c[p]+=1
open('both.lab','w').write('\n'.join(out)+'\n'); print(len(out),len(have)); print('\n'.join(f'{n} {p}' for p,n in c.most_common()))
