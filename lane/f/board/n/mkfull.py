import re,subprocess
R='/legion/scratch/tmp/i10462/'; D=R+'f/board/n/'
rd=lambda p:[l.strip() for l in open(p) if l.strip().startswith('//')]
full=rd(D+'full.txt'); api=rd(D+'api2.txt')
base=lambda l:re.sub(r'_shard_\d+$','',l)
pk=sorted({l[2:].split(':')[0] for l in full if '/api/tests/' not in l and l.startswith('//packages/envoy')})
oth=subprocess.run(['python3',R+'tools/labels.py',R+'c-board',*pk],capture_output=True,text=True).stdout.split('\n')
known={l for l in api+oth if l}
bases={base(l) for l in full}
out=[]; gone=[]
for l in full:
    if l.startswith('//packages/envoy') and l not in known: gone.append(l)
    elif l.endswith('features_delivery_lib'): gone.append(l)
    else: out.append(l)
new=[l for l in sorted(known) if base(l) in bases and l not in out]
open(D+'full2.txt','w').write('\n'.join(out+new)+'\n')
print(len(out),'kept',len(new),'new:',new); print('unknown or gone:',gone)
