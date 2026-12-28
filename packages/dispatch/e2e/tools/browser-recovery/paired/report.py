from observe import *
import csv
from collections import Counter
src=Path(__file__).parent;arm=Path(sys.argv[1]);identity=json.loads((src/'identities.json').read_text()); rows=[];targets=[]
def check(actual,expected,label):
    assert actual and Counter(actual)==Counter(expected),('UNKNOWN '+label,actual,expected)
def catch(action,message):
    try:action()
    except AssertionError as e: print('REJECTED',message,str(e)[:64]);return
    raise AssertionError('missed '+message)
beps=[json.loads(line) for line in (arm/'bep.json').read_text().splitlines()];targetsWanted=['//packages/dispatch:e2e_full_shard_'+n for n in identity]
receipts=[(e['id']['testResult']['label'],e['testResult'])for e in beps if 'testResult'in e];labels=[l for l,r in receipts]
catch(lambda:check(labels[1:],targetsWanted,'label'),'missing label'); check(labels,targetsWanted,'label')
for label,result in receipts:
    assert result['status']=='PASSED'and not result.get('cachedLocally')and not result.get('executionInfo',{}).get('cachedRemotely')
    number=label.split('_')[-1];loc=arm/'testlogs/packages/dispatch'/label.split(':')[1];files=loc/'test.outputs';ev=load_events(files);rs=cases(ev)
    expect=identity[number];actual=[v['title']for v in rs];catch(lambda:check(actual[1:],expect,'row'),'missing terminal row');check(actual,expect,'row')
    rowlabels=[('chromium','foot-sweep.e2e.ts',s)for s in expect]
    ran=[tuple(json.loads(l)) for l in (files/f'rows/full-shard-{number}.ran.jsonl').read_text().splitlines()];check(ran,rowlabels,'plan vs blob')
    selection=[tuple(json.loads(l))for l in (files/f'rows/full-shard-{number}.selection.jsonl').read_text().splitlines()];assert len(selection)==len(set(selection))==29 and set(ran)<=set(selection)
    assert {r['worker']for r in rs}==set(range(4));requests={i:server((files/f'dispatch-e2e-record/workers/worker-{i}/dispatch.log').read_text(errors='replace')) for i in range(4)}
    log=(loc/'test.log').read_text(errors='replace');allseeds=re.findall(r'stack \d+ seeded (.+?) ([a-f0-9]{16}) in (\d+) ms',log);copies=re.findall(r'seeded (\d+) block states once .+? in (\d+) ms, and loaded each into (\d+) other stacks by (\d+) ms \((\d+) loads',log)
    declared=set(json.loads(one(re.findall(r'PILOT_KEYS (\[[^\n]+\])',log)))) if arm.name.startswith(('full','selected')) else None
    actualKeys=set();total=known=0
    for q in rs:
        st=q['steps'];load=q['load'];hook=q['hook'];assert q['kind']=='load';nav=min(s['startTime']for s in st if s['title']=='Navigate');assert hook<=nav<=load
        def intervals(title):return [(s['startTime'],s['startTime']+s['duration'])for s in st if s['title']==title]
        def duration(title):return sum(b-a for a,b in intervals(title))
        restore=[s for s in st if s['title'].startswith('blockState restore ')]
        if arm.name!='base':
            part=one(restore);actualKeys.add(part['title'][len('blockState restore '):].rsplit(' ',1)[0]);assert one(q['restores'])[1]<=nav
        req=calls(q,requests[q['worker']]);off=q['end']-q['start'];total+=off;known+=load-hook
        stdout=''.join((base64.b64decode(x['params']['data']).decode(errors='replace') if x['params'].get('isBase64') else x['params'].get('data',''))for x in ev if x['method']=='onStdIO' and x['params'].get('resultId')==q['id']);browser=re.findall(r'PILOT_BROWSER (\w+) (\d+) (\d+)',stdout);route=[s for s in st if s['title'].startswith('pilot route ready ')]
        first=next((v for v in browser if v[0].startswith('loaded_')),None)
        rows.append(dict(arm=arm.name,shard=number,worker=q['worker'],title=q['title'],duration=off,hook=hook,load=load,setup=load-hook,page=q['page'],beforeNav=nav-hook,navLoad=load-nav,hookMs=duration('Before Hooks'),launch=duration('Launch browser'),seedWait=duration("blockState wait for the run's states"),restore=sum(b-a for a,b in q['restores']),sql=duration('restore'),context=one(intervals('Create context')[:1])[1]-intervals('Create context')[0][0] if intervals('Create context') else None,createPage=intervals('Create page')[0][1]-intervals('Create page')[0][0] if intervals('Create page') else None,firstRouteReady=route[0]['startTime']-load if route else None,firstRouteWait=route[0]['duration']if route else None,nodeCalls=len(req),nodeRoutes=tuple(sorted(Counter(req).items())),editorLoad=first[0]if first else 'UNKNOWN',browser=browser))
    loaded=setup=0
    if arm.name!='base':
        c=one(copies);loaded=int(c[4]);setup=int(one(re.findall(r'the setup returns (\d+) ms after',log)));assert int(c[0])==len(allseeds) and loaded==3*len(allseeds)
        if declared is not None:check(list(declared),list(actualKeys),'declared vs restored')
        seeded=[row[0]for row in allseeds];assert len(set(seeded))==len(seeded)
        if arm.name.startswith('selected'):check(seeded, list(actualKeys),'unused or missing seed')
        else:
            assert len(seeded)==7;catch(lambda:check(seeded,list(actualKeys),'surplus'),'unused seed')
    pw=one([e['params']['result']for e in ev if e['method']=='onEnd']);a=pw['startTime'];b=a+round(pw['duration']);first=min(q['start']for q in rs);last=max(q['end']for q in rs);assert a<=first<last<=b+1
    targets.append(dict(arm=arm.name,shard=number,tests=len(rs),rowMS=total,seedMS=known,pct=round(100*known/total,4),seeds=len(allseeds),used=len(actualKeys),copies=loaded,seedStartToReturn=setup,pwPre=first-a,pwSpan=last-first,pwPost=b-last,attempt=int(result['testAttemptDurationMillis'])))
for name,vs in [('measurements',rows),('targets',targets)]:
    with(arm/(name+'.tsv')).open('w')as f:
        writer=csv.DictWriter(f,fieldnames=list(vs[0]),delimiter='\t');writer.writeheader();writer.writerows(vs)
groups=Counter((r['page'],r['nodeRoutes']) for r in rows if r['nodeCalls']);duplicates=sum(v for v in groups.values() if v>1)
gates=dict(share=sum(r['setup']for r in rows)/sum(r['duration']for r in rows),maxRequests=max(q['nodeCalls']for q in rows),duplicateRows=duplicates)
(arm/'gates.json').write_text(json.dumps(gates)+'\n');print('measured gates',gates)
print((arm/'targets.tsv').read_text());print('editor',Counter(r['editorLoad']for r in rows));print('Node maximum',max(q['nodeCalls']for q in rows));print('5% gate',sum(x['setup']for x in rows)/sum(x['duration']for x in rows))
