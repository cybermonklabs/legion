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

for arm in sorted(x.split('/')[0] for x in raw if x.endswith('/bep.json')):
    cost=json.loads(raw[arm+'-cost.json']);index=cost['seed']['attempts'];bytarget=defaultdict(list)
    for item in index:bytarget[item['target']].append(item)
    beps=[json.loads(line) for line in raw[arm+'/bep.json'].splitlines()]; result={e['id']['testResult']['label']:e['testResult'] for e in beps if 'testResult' in e}
    assert len(result)==6 and set(result)==set(bytarget)
    for name,v in result.items():
        assert v['status']=='PASSED' and not v.get('cachedLocally') and not v.get('executionInfo',{}).get('cachedRemotely')
        shard=int(name.split('_')[-1]); folder=arm+'/testlogs/packages/dispatch/'+name.split(':')[1]+'/';files=folder+'test.outputs/'
        plog=raw[folder+'test.log'].decode(errors='replace'); logs={i:raw[files+'dispatch-e2e-record/workers/worker-'+str(i)+'/postgres.log'].decode(errors='replace') for i in range(4)}
        sql={w:[(dtms(m[1]),int(m[2])) for m in re.findall(r'(?m)^((\d+-\d+-\d+ \d+:\d+:\d+\.\d+)) UTC \[\d+\] LOG:\s+restore: the block (\d+) ms',log)] for w,log in logs.items()};seeded=re.findall(r'stack (\d+) seeded (.*) ([a-f0-9]{16}) in (\d+) ms',plog);dumps=re.findall(r'stack (\d+) dumped e2e_block_([a-f0-9]{16}) in (\d+) ms',plog)
        setup=re.search(r'the setup returns (\d+) ms after the seeding began',plog);loaded=re.search(r'seeded (\d+) block states once .*? in (\d+) ms, and loaded each into (\d+) other stacks by (\d+) ms \((\d+) loads',plog)
        entry=next(z for k,z in raw.items() if k.startswith(files+'blob-report/') and k.endswith('.zip')); starts={};ends={};titles={};steps={};durs={}
        for e in events(entry):
            p=e.get('params',{});m=e['method']
            if m=='onProject':titles.update(dict(walk(p['project']['suites'])))
            if m=='onTestBegin':starts[p['result']['id']]={**p['result'],'title':titles[p['testId']]}
            if m=='onTestEnd':ends[p['result']['id']]=p['result']
            if m in ('onStepBegin','onStepEnd'):
                s=p['step'];key=(p['resultId'],s['id']);
                if m=='onStepBegin':steps[key]=s
                else:durs[key]=s['duration']
        assert starts and starts.keys()==ends.keys() and len(starts)==len(bytarget[name]); current=[];used=set()
        for rid,started in sorted(starts.items(),key=lambda kv:kv[1]['startTime']):
            duration=ends[rid]['duration']; assert ends[rid]['status']=='passed'; w=started['parallelIndex'];st=started['startTime'];title=started['title'];costrow=[x for x in bytarget[name] if title in x['identity']]; assert len(costrow)==1,(name,title,len(costrow));costrow=costrow[0]; paid=costrow['seedPhaseMs'];byTitle=defaultdict(list)
            for key,s in steps.items():
                if key[0]==rid:byTitle[s['title']].append((s['startTime'],s['startTime']+durs[key]))
            rest=[(k,*r) for k,rs in byTitle.items() if k.startswith('blockState restore ') for r in rs];assert len(rest)<=1
            seed,wrapper,startgap,sqlms,after,sqlcall,done='-',0,0,0,0,0,0
            if rest:
                k,a,b=rest[0];wrapper=b-a;seed=k.rsplit(' ',1)[-1];used.add(seed);s0,s1=byTitle['restore'][0];sqlcall=s1-s0
                found=[(stop,ms) for stop,ms in sql[w] if s0-2<=stop<=s1+2];assert len(found)==1,(arm,shard,w,found,s0,s1,sql[w]);stop,sqlms=found[0];startgap=stop-sqlms-s0;after=s1-stop;done=stop
            waits=union(byTitle["blockState wait for the run's states"]);hooks=union(byTitle['Before Hooks']);at=started['startTime'];assert paid>=wrapper
            current.append(dict(arm=arm,shard=shard,worker=w,start=at,end=at+duration,title=title,ms=duration,seed=seed,paid=paid,wrapper=wrapper,other=paid-wrapper,wait=waits,hooks=hooks,sqlcall=sqlcall,beforeSQL=startgap,sqlBody=sqlms,afterSQL=after,lastSQL=done,loadReceipts=sum(1 for el in ends[rid].get('attachments',[]) if el.get('name')=='dispatch-first-page-v1')))
        rows+=current
        first=min(r['start'] for r in current);last=max(r['end'] for r in current);beg=int(v['testAttemptStartMillisEpoch']);dur=int(v['testAttemptDurationMillis']);pre=first-beg;post=beg+dur-last
        shards.append(dict(arm=arm,shard=shard,attempt=dur,pre=pre,span=last-first,post=post,setup=int(setup[1]) if setup else 0,loadEnd=int(loaded[4]) if loaded else 0,loads=int(loaded[5]) if loaded else 0,seeds=len(seeded),used=len(used),wasted=sum(int(ms) for _,_,seed,ms in seeded if seed not in used),seedTotal=sum(int(t[-1]) for t in seeded),dumpTotal=sum(int(t[-1]) for t in dumps),rows=len(current),rowMs=sum(r['ms'] for r in current),wait=sum(r['wait'] for r in current),longest=max(r['ms'] for r in current),critical=max(current,key=lambda r:r['end'])['title']))
    vals=[r for r in rows if r['arm']==arm]; summ={k:sum(r[k] for r in vals) for k in ['ms','paid','wrapper','other','sqlcall','beforeSQL','sqlBody','afterSQL','wait','hooks','loadReceipts']};assert len(vals)==29 and len({r['title'] for r in vals})==29 and abs(summ['paid']/summ['ms']-cost['seed']['share'])<0.00001
    arms.append(dict(arm=arm,rows=len(vals),**summ,seedShare=summ['paid']/summ['ms'],restoreShare=summ['wrapper']/summ['ms'],excess=summ['paid']-0.05*summ['ms']))
assert len(arms)==10 and len(shards)==60
for number in range(2047,2053):
    sets=[{r['title'] for r in rows if r['arm']==arm['arm'] and r['shard']==number} for arm in arms]; assert sets[0] and all(group==sets[0] for group in sets)
assert len([r for r in rows if r['wrapper']])==140
for n,vs in [('rows',rows),('shards',shards),('arms',arms)]:tsv(n+'.tsv',vs)
print('Arm cost ms:');print((out/'arms.tsv').read_text());print('Shard medians:');
for s in range(2047,2053):
    for side in ('base','head'):
        matches=[d for d in shards if d['arm'].startswith(side) and d['shard']==s];print(s,side,*[f'{k}={median(x[k] for x in matches)}' for k in ('attempt','pre','span','post','setup','loadEnd','seeds','used','wasted','dumpTotal','rowMs','wait')]);
for k in ('beforeSQL','afterSQL','sqlBody','sqlcall'):
    vs=[r[k] for r in rows if r['wrapper']];print(k,len(vs),min(vs),median(vs),max(vs))
