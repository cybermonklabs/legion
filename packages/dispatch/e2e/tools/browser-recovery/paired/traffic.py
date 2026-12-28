from pathlib import Path
import re,tarfile,datetime,sys,collections,csv,io
from decimal import Decimal
archive,destination=map(Path,sys.argv[1:]);inputs={}
with tarfile.open(archive) as tf:
    for f in tf:
        if f.isfile()and f.name.endswith(('/dispatch.log','/measurements.tsv','/test.log')):inputs[f.name.removeprefix('mainwatch/')]=tf.extractfile(f).read().decode(errors='replace')
def ts(x):
    assert x.endswith('Z');sec,_,frac=x[:-1].partition('.')
    return int(datetime.datetime.fromisoformat(sec+'+00:00').timestamp())*1000+Decimal('0.'+frac)*1000
def load(files,rows):
    missing=[];out=[]
    for row in rows:
        arm,num,w=[row[x]for x in ['arm','shard','worker']];dir=f'{arm}/testlogs/packages/dispatch/e2e_full_shard_{num}/';path=dir+f'test.outputs/dispatch-e2e-record/workers/worker-{w}/dispatch.log'
        if not files.get(path):missing.append(path);continue
        a,b=int(row['hook']),int(row['load']);counts=collections.Counter();seen=0
        for line in files[path].splitlines():
            if 'msg="dispatch: request"' not in line:continue
            seen+=1;user=re.search(r'user_agent=(\S+)',line)[1];kind='Node' if user=='node'else 'Bun' if user.startswith('Bun/') else 'browser'if 'Mozilla' in user else 'other';t=ts(re.search(r' request_started_at=(\S+)',line)[1]);end=ts(re.search(r'time=(\S+)',line)[1])
            if a<=t<b:
                counts[kind]+=1
                if end>b:counts[kind+'Cross']+=1
            elif b<=t<int(row['hook'])+int(row['duration']):counts[kind+'Later']+=1
        assert seen,('UNKNOWN unreadable worker',path)
        out.append(dict(arm=arm,shard=num,worker=w,title=row['title'],hook=a,load=b,seedRequests=int(row['nodeCalls']),**{k:counts[k]for k in ('Node','Bun','browser','other','NodeCross','BunCross','browserCross','NodeLater','BunLater','browserLater')}))
    if missing:raise ValueError('UNKNOWN missing worker '+', '.join(sorted(set(missing))))
    return out
rows=[r for f,t in inputs.items() if f.endswith('/measurements.tsv') for r in csv.DictReader(io.StringIO(t),delimiter='\t')];assert len(rows)==54
required='selected1/testlogs/packages/dispatch/e2e_full_shard_2051/test.outputs/dispatch-e2e-record/workers/worker-1/dispatch.log';assert required in inputs
try:load({k:v for k,v in inputs.items() if k!=required},rows)
except ValueError as e:assert required in str(e);print(e)
else:raise RuntimeError('missed missing log')
result=load(inputs,rows);assert len(result)==len(rows)
with (destination/'traffic.tsv').open('w')as out:
    writer=csv.DictWriter(out,fieldnames=list(result[0]),delimiter='\t');writer.writeheader();writer.writerows(result)
for arm in ['reference','full1','selected1','selected2','full2','base']:
    for shard in ('2047','2051'):
        rs=[r for r in result if r['arm']==arm and r['shard']==shard];print(arm,shard,{k:sum(r[k]for r in rs)for k in ('seedRequests','Node','Bun','browser','other','NodeCross','BunCross','browserCross')})
