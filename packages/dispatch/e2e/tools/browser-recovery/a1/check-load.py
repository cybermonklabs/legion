from observe import *
from collections import Counter
folder=Path(sys.argv[1]);files=folder/'testlogs/packages/dispatch/e2e_spec_inbox_threads/test.outputs'
ev=load_events(files);rs=cases(ev);assert rs
wanted=[tuple(json.loads(r))for r in one(list((files/'rows').glob('*.selection.jsonl'))).read_text().splitlines()]
ran=[tuple(json.loads(r))for r in one(list((files/'rows').glob('*.ran.jsonl'))).read_text().splitlines()]
assert wanted and Counter(wanted)==Counter(ran) and Counter(r[-1]for r in wanted)==Counter(r['title'] for r in rs),'UNKNOWN row coverage'
log=files/'dispatch-e2e-record/workers/worker-0/dispatch.log';req=server(log.read_text());total=0;score=0;counts=[];groups=Counter()
projects={}
for e in ev:
    if e['method']=='onProject':
        p=e['params']['project'];projects.update({tid:p['name']for tid,title in walk(p['suites'])})
own={e['params']['result']['id']:projects[e['params']['testId']]for e in ev if e['method']=='onTestBegin'}
for r in rs:
    print('receipt',own[r['id']],r['title'],r['kind'],flush=True);assert r['worker']==0 and r['kind']=='load','UNKNOWN load or worker';setup=r['load']-r['hook'];duration=r['end']-r['start'];labels=calls(r,req);counts.append(len(labels));score+=setup;total+=duration
    if labels:groups[(own[r['id']],r['page'],tuple(sorted(labels)))]+=1
    print('setup',setup,'duration',duration,'node calls',len(labels),flush=True)
dup=sum(n for n in groups.values()if n>1);print('setup',score,'total',total,'share',score/total,'max',max(counts),'duplicates',dup)
assert score/total<=.05 and max(counts)<=2 and not dup,'cost gate'
