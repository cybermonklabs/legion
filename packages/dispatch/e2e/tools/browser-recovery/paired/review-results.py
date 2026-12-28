import sys,tarfile,csv,re,json,zipfile,base64,io,statistics,collections
from pathlib import Path
from decimal import Decimal
from datetime import datetime
archive,location=map(Path,sys.argv[1:]); rows=[];shards=[];summaries=[];logs={};population={};arms=['reference','full1','selected1','selected2','full2','base']
with tarfile.open(archive)as tf:
    for m in tf:
        if m.isfile() and m.name.endswith(('.log','.zip','.json','.jsonl','/cost-exit','.tsv','/exit')):logs[m.name.removeprefix('mainwatch/')]=tf.extractfile(m).read()
def content(name):return logs[name].decode(errors='replace')
def save(name,values):
    assert values
    with (location/name).open('w') as f:
        writer=csv.DictWriter(f,fieldnames=list(values[0]),delimiter='\t');writer.writeheader();writer.writerows(values)
def only(xs):
    assert len(xs)==1,('UNKNOWN',len(xs));return xs[0]
def browserlog(events):
    seen=collections.defaultdict(list)
    for e in events:
        if e['method']!='onStdIO':continue
        p=e['params'];s=base64.b64decode(p['data']).decode(errors='replace')if p.get('isBase64')else p['data']
        for what,when,origin in re.findall(r'PILOT_BROWSER (\w+) (\d+) (\d+)',s):seen[p.get('resultId')].append((what,int(when),int(origin)))
    return seen
def requestTimes(path):
    routes=[];seen=0
    for l in content(path).splitlines():
        if 'msg="dispatch: request"' not in l:continue
        seen+=1
        when=re.search(r' request_started_at=(\S+)',l)[1];assert when.endswith('Z')
        sec,_,frac=when[:-1].partition('.')
        t=1000*int(datetime.fromisoformat(sec+'+00:00').timestamp())+1000*Decimal('0.'+frac)
        if 'user_agent=node 'in l:routes.append((t,re.search(r' route=(\S+)',l)[1]))
    assert seen, ('UNKNOWN missing requests',path);return routes
def walk(tests):
    for t in tests:
        if 'testId'in t:yield t['testId'],t['title']
        yield from walk(t.get('entries',[]))
expected=json.loads((location/'identities.json').read_text());print(content('boundaries.log'))
for arm in arms:
    current=[];actual=[];assert int(content(arm+'/exit'))==0
    beps=[json.loads(line)for line in content(arm+'/bep.json').splitlines()];attempts=[(e['id']['testResult']['label'],e['testResult'])for e in beps if 'testResult'in e]
    assert sorted(label.split('_')[-1]for label,value in attempts)==sorted(expected)
    for lab,be in attempts:
        num=lab.split('_')[-1];assert not be.get('cachedLocally')and not be.get('executionInfo',{}).get('cachedRemotely')and be['status']=='PASSED'
        prefix=arm+'/testlogs/packages/dispatch/'+lab.split(':')[1]+'/';testlog=content(prefix+'test.log');folder=prefix+'test.outputs/'
        runs=[tuple(json.loads(l)) for l in content(folder+'rows/full-shard-'+num+'.ran.jsonl').splitlines()];assert sorted(runs)==sorted(('chromium','foot-sweep.e2e.ts',title)for title in expected[num]);selection=content(folder+'rows/full-shard-'+num+'.selection.jsonl');assert len(set(selection.splitlines()))==29 and population.setdefault(num,selection)==selection
        path=only([k for k in logs if k.startswith(folder+'blob-report/')and k.endswith('.zip')]);ev=[json.loads(l)for l in zipfile.ZipFile(io.BytesIO(logs[path])).read('report.jsonl').splitlines()];browser=browserlog(ev)
        begins={};ends={};titles={};timing=collections.defaultdict(dict);info=collections.defaultdict(list);workers={i:requestTimes(folder+f'dispatch-e2e-record/workers/worker-{i}/dispatch.log')for i in range(4)}
        for e in ev:
            p=e.get('params')or {};m=e['method'];rid=p.get('resultId')
            if m=='onProject':titles.update(walk(p['project']['suites']))
            if m=='onTestBegin':
                v=p['result'];assert v['id']not in begins and v['retry']==0;begins[v['id']]=(p['testId'],v['startTime'],v['parallelIndex'])
            if m=='onTestEnd':
                v=p['result'];assert v['id']not in ends and v['status']=='passed' and begins[v['id']][0]==p['test']['testId'];ends[v['id']]=v['duration']
            if m=='onAttach':
                assert p['testId']==begins[rid][0]; info[rid].extend(json.loads(base64.b64decode(a['base64']))for a in p['attachments']if a['name']=='dispatch-first-page-v1')
            if m=='onStepBegin':
                s=p['step'];timing[rid][s['id']]=[s['title'],s['startTime']]
            if m=='onStepEnd':
                s=p['step'];timing[rid][s['id']].append(s['duration'])
        assert begins.keys()==ends.keys()==info.keys() and sorted(titles[t]for t,_,_ in begins.values())==sorted(expected[num]);assert {w for t,a,w in begins.values()}==set(range(4))
        first=min(a for _,a,_ in begins.values());pw=only([e['params']['result']for e in ev if e['method']=='onEnd']);a=pw['startTime'];b=a+round(pw['duration']);last=0;found=set();group=[]
        for rid,(t,start,w)in begins.items():
            steps=list(timing[rid].values());title=titles[t];marker=only(info[rid]);assert marker['kind']=='load';load=marker['loadEpochMs'];hook=only([s for k,s,d in steps if k=='Before Hooks']);finish=only([s for k,s,d in steps if k=='After Hooks']);nav=min(s for k,s,d in steps if k=='Navigate');assert start<=hook<=nav<=load<finish
            last=max(last,max(s+d for k,s,d in steps));restores=[(s,s+d)for k,s,d in steps if k.startswith('blockState restore ')];found.update(k.removeprefix('blockState restore ') for k,s,d in steps if k.startswith('blockState restore '));assert len(restores)==(arm!='base') and all(hook<=u<v<=nav for u,v in restores)
            def duration(label):return sum(d for k,s,d in steps if k==label and hook<=s<load)
            calls=tuple(sorted(r for u,r in workers[w] if hook<=u<load and not any(x<=u<y for x,y in restores)))
            view=browser[rid];firstload=next(((what,when,origin)for what,when,origin in view if what.startswith('loaded_')),('unknown',0,0));kind,at,origin=firstload;seen=[(what,when)for what,when,o in view if o==origin];control=any(what=='editor_control'for what,u in seen);node=next((u for what,u in seen if what=='editor'),None);ready=[(s,d)for k,s,d in steps if k.startswith('pilot route ready ')]
            group.append(dict(arm=arm,shard=num,worker=w,title=title,ms=ends[rid],scope=load-hook,page=marker['page'],launch=duration('Launch browser'),wait=duration("blockState wait for the run's states"),restore=sum(y-x for x,y in restores),toNav=nav-hook,navLoad=load-nav,editor=kind if control else 'unknown',editorAt=node-load if node else None,resource=any(what=='editor_resource'for what,u in seen),control=control,browserLoadMinusReceipt=at-load if at else None,readyDelay=ready[0][0]-load if ready else None,readyCost=ready[0][1]if ready else None,nodeCount=len(calls),calls=calls))
        assert a<=first<last<=b+1,(a,first,last,b)
        states=re.findall(r'stack \d+ seeded (.+? [0-9a-f]{16}) in \d+ ms',testlog);setup=0;copies=0;done=0
        if arm!='base':
            assert len(states)==len(set(states)) and set(states)>=found
            if arm.startswith('selected'):assert set(states)==found
            else:assert len(states)==7
            setup=int(only(re.findall(r'the setup returns (\d+) ms after',testlog)))
            done,copies=map(int,only(re.findall(r'and loaded each into 3 other stacks by (\d+) ms \((\d+) loads',testlog)));assert copies==3*len(states)
        count=sum(r['ms']for r in group);total=sum(r['scope']for r in group);current.extend(group)
        actual.append(dict(arm=arm,shard=num,rows=len(group),ms=count,scope=total,pct=round(total*100/count,3),seeds=len(states),used=len(found),copies=copies,returnMS=setup,doneMS=done,pwPre=first-a,throughLastStep=last-first,pwPost=b-last,attempt=int(be['testAttemptDurationMillis'])))
    assert len(current)==9 and len(actual)==2
    signatures=collections.Counter((r['page'],r['calls'])for r in current if r['nodeCount']);den=sum(r['ms']for r in current);num=sum(r['scope']for r in current)
    summaries.append(dict(arm=arm,rows=len(current),ms=den,scope=num,pct=round(100*num/den,3),maximum=max(r['nodeCount']for r in current),duplicates=sum(n for n in signatures.values()if n>1),**{k:sum(r[k]for r in current)for k in ['launch','wait','restore','toNav','navLoad','control','resource']},**{k:sum(r[k]for r in actual)for k in ['seeds','copies','pwPre','throughLastStep','pwPost','attempt']},legacy=int(content(arm+'/cost-exit'))))
    rows.extend(current);shards.extend(actual)
    save('review-rows.tsv',rows);save('review-shards.tsv',shards);save('review-arms.tsv',summaries)
    if arm+'/gates.json'in logs:
        recorded=json.loads(content(arm+'/gates.json'));assert recorded['share']==num/den and recorded['maxRequests']==summaries[-1]['maximum'] and recorded['duplicateRows']==summaries[-1]['duplicates']
print((location/'review-arms.tsv').read_text());print((location/'review-shards.tsv').read_text());print('editor status',collections.Counter(r['editor'] for r in rows))
