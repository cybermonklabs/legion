import re,subprocess,collections
W='/legion/scratch/tmp/i10462/c-obs'
g=lambda *a:subprocess.run(['git','-C',W,*a],capture_output=True,text=True).stdout
d=g('diff','-U0','HEAD~1','HEAD','--','*.go','*.ts')
ids=collections.Counter()
for l in d.splitlines():
    if l.startswith('-') and not l.startswith('---'): ids.update(re.findall(r'[A-Za-z_][A-Za-z0-9_]{3,}',re.sub(r'"[^"]*"','',l)))
names=sorted(ids)
open('/tmp/obs_ids','w').write('\n'.join(names))
out=subprocess.run(['git','-C',W,'grep','-ohwE','-f','/tmp/obs_ids','HEAD','--','packages/envoy/**/*.go','packages/pi-legion/**/*.ts'],capture_output=True,text=True)
c=collections.Counter(out.stdout.split())
print(len(names),'names'); print('used at most once now:',[n for n in names if 0<c[n]<=1])
