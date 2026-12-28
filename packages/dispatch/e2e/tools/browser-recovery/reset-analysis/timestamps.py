import json, csv, re, io, zipfile, sys, tarfile, pathlib, datetime, statistics, collections
from statistics import median
from collections import defaultdict,Counter
from datetime import datetime,timezone
archive=pathlib.Path(sys.argv[1]);out=pathlib.Path(sys.argv[2]);out.mkdir(exist_ok=True)
raw={};rows=[];shards=[];arms=[]
with tarfile.open(archive) as tar:
    for mem in tar:
        if mem.isfile() and mem.name.endswith(('bep.json','cost.json','/test.log','/postgres.log','/dispatch.log','.ran.jsonl','.selection.jsonl','.zip')):
            name=mem.name.removeprefix('mainwatch/'); raw[name]=tar.extractfile(mem).read()

def walk(entries):
    for e in entries:
        if 'testId' in e: yield e['testId'],e['title']
        elif 'entries' in e:yield from walk(e['entries'])

def dtms(x):return round(datetime.strptime(x,'%Y-%m-%d %H:%M:%S.%f').replace(tzinfo=timezone.utc).timestamp()*1000)
def union(segs):
    end=n=0
    for a,b in sorted(segs):n+=max(0,b-max(end,a));end=max(end,b)
    return n

def tsv(filename,vs):
    with (out/filename).open('w') as f:
        w=csv.DictWriter(f,fieldnames=vs[0].keys(),delimiter='\t',lineterminator='\n');w.writeheader();w.writerows(vs)

def events(z):
    with zipfile.ZipFile(io.BytesIO(z)) as zf:
        for line in zf.open('report.jsonl'):yield json.loads(line)


for arm in sorted(x.split('/')[0] for x in raw if x.endswith('/bep.json') and not x.startswith('previous/')):
    beps=[json.loads(l)for l in raw[arm+'/bep.json'].splitlines()];clock0=int(next(x['started']['startTimeMillis']for x in beps if 'started'in x));clock1=int(next(x['finished']['finishTimeMillis']for x in beps if 'finished'in x))
    acts={x['id']['testResult']['label']:x['testResult']for x in beps if 'testResult'in x};assert len(acts)==6
    for lab,v in acts.items():
        folder=arm+'/testlogs/packages/dispatch/'+lab.split(':')[1]+'/test.outputs/'
        reports=[p for k,p in raw.items() if k.startswith(folder+'blob-report/')and k.endswith('.zip')];assert len(reports)==1
        entries=list(events(reports[0]));result=[e['params']['result'] for e in entries if e['method']=='onEnd'];assert len(result)==1 and result[0]['status']=='passed'
        pw=result[0];t0=pw['startTime'];dur=round(pw['duration']);t1=t0+dur;starts={e['params']['result']['id']:e['params']['result']['startTime']for e in entries if e['method']=='onTestBegin'};ends={e['params']['result']['id']:e['params']['result']['duration']+starts[e['params']['result']['id']]for e in entries if e['method']=='onTestEnd'}
        first=min(starts.values());last=max(ends.values());assert clock0<=t0<=first<=last<=t1+1<=clock1+1,(arm,lab,clock0,t0,first,last,t1,clock1)
        assert starts.keys()==ends.keys();span=last-first;coverage=union([(starts[k],ends[k])for k in starts]);a0=int(v['testAttemptStartMillisEpoch']);elapsed=int(v['testAttemptDurationMillis']);a1=a0+elapsed
        shards.append(dict(arm=arm,shard=lab[-4:],tests=len(starts),invocation=clock1-clock0,attempt=elapsed,pw=dur,prePW=first-t0,span=span,covered=coverage,gaps=span-coverage,postPW=t1-last,outsidePW=dur-coverage,attemptOutsidePW=elapsed-dur,apparentBepPost=a1-last,bepToPW=t0-a0,pwEndsPastBEP=t1-a1))
    group=[s for s in shards if s['arm']==arm];assert sum(x['tests']for x in group)==29
    arms.append(dict(arm=arm,bepNegative=sum(x['apparentBepPost']<0 for x in group),pwNegative=sum(x['postPW']<0 for x in group),**{k:sum(x[k]for x in group)for k in ['attempt','pw','prePW','covered','gaps','postPW','outsidePW','attemptOutsidePW']}))
assert len(shards)in (24,60)
tsv('clock-shards.tsv',shards);tsv('clock-arms.tsv',arms);print((out/'clock-arms.tsv').read_text());print('residual limits',min(x['attemptOutsidePW']for x in shards),max(x['attemptOutsidePW']for x in shards));print('clock mismatches',sum(x['apparentBepPost']<0 for x in shards),len(shards));
if len(shards)==60:
    for n in range(2047,2053):
        def med(side,k): return median(x[k]for x in shards if x['arm'].startswith(side)and x['shard']==str(n))
        print(n,{k:(med('base',k),med('head',k))for k in ['attempt','prePW','span','postPW','attemptOutsidePW']})
