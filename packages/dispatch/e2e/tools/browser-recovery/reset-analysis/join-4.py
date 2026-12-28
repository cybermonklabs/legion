import json, csv, re, io, zipfile, sys, tarfile, pathlib, datetime, statistics, collections
from statistics import median
from collections import defaultdict,Counter
from datetime import datetime,timezone
archive=pathlib.Path(sys.argv[1]);out=pathlib.Path(sys.argv[2]);out.mkdir(exist_ok=True)
raw={};rows=[];shards=[];arms=[]
with tarfile.open(archive) as tar:
    for mem in tar:
        if mem.isfile() and mem.name.endswith(('bep.json','cost.json','/test.log','postgres.log','/dispatch.log','.ran.jsonl','.selection.jsonl','.zip')):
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


import base64
from statistics import median
from datetime import datetime

def epoch(s): return int(s.replace('.',''))
def timestamp(s): return datetime.fromisoformat(s).timestamp()*1000

def decode(pg,d):
    logged=[s.split('@',6) for s in pg.splitlines() if s.startswith('B0@') and '@LOG:  ' in s]
    opened={p:(u,epoch(tm),line.split('application_name=')[-1])for _,tm,p,u,_,_,line in logged if 'connection authorized' in line and 'application_name=' in line}
    assert len(opened)==pg.count('connection authorized:'), 'UNKNOWN authorization record'
    sessions={p:u for p,(u,_,app) in opened.items() if app=='request-obs-a'}
    assert sessions,'UNKNOWN request sessions'
    starts={u:opened[p][1] for p,u in sessions.items()}
    ends={u:epoch(tm) for _,tm,p,u,app,_,line in logged if 'disconnection:' in line and app=='request-obs-a'}
    # Go runtime println() and slog can interleave, without losing a byte. Count only complete PID + timestamp pairs.
    repaired=re.sub(r'time=\d{4}-[^\n]*\n','',d)
    events=[(int(tm)/1000,p)for tm,p in re.findall(r'B0_acquire (\d{16}) (\d+) ',repaired)]
    assert len(events)==d.count('B0_acquire')>0,('UNKNOWN acquisitions',len(events),d.count('B0_acquire'))
    assert all(p in opened for tm,p in events), ('UNKNOWN request authorization',set(p for _,p in events)-set(opened))
    acquired=[(tm,sessions[p])for tm,p in events if p in sessions]
    assert acquired, "UNKNOWN primary request acquisitions"
    assert all(starts[u]<=t+1 and t<=ends.get(u,float('inf'))+1 for t,u in acquired), 'UNKNOWN session lifetime'
    return logged,opened,starts,ends,acquired

def one(xs,why):
    assert len(xs)==1,(why,len(xs));return xs[0]
def rejected(fn,label):
    try: fn()
    except AssertionError as e:print('DETECTED',label,str(e)[:150]);return
    raise RuntimeError(label+' accepted')

def matched(arm):
    items=[json.loads(l)for l in raw[arm+'/bep.json'].splitlines()]
    receipts=[(x['id']['testResult']['label'],x['testResult'])for x in items if 'testResult'in x]; m=dict(receipts)
    expected={'//packages/dispatch:e2e_full_shard_'+str(i) for i in range(2047,2053)} if arm!='previous' else {'//packages/dispatch:e2e_cross_build_previous_transport'}
    assert set(m)==expected and len(receipts)==len(m),'UNKNOWN labels'
    assert all(r['status']=='PASSED' and not r.get('cachedLocally') and not r.get('executionInfo',{}).get('cachedRemotely') for _,r in receipts)
    return m

def cross(pg,d):
    logged,opened,starts,ends,acq=decode(pg,d);writes=[]
    for _,tm,p,u,app,_,line in logged:
        if 'B0_write ' not in line: continue
        table,xid=line.split('B0_write ')[1].split()
        assert opened[p][0]==u and opened[p][1]<=epoch(tm) and opened[p][2]==app
        writes.append(dict(server=app,table=table,transaction=xid,pid=p,session=u,ms=epoch(tm)))
    assert len(writes)==8 and len({v['transaction']for v in writes})==8,'UNKNOWN cross-build transactions'
    for name in ['obs-b','request-obs-a']:
        rs=[v for v in writes if v['server']==name]; assert [v['table'] for v in rs]==['projects','issues','asks','comments']
        assert len(set(v['session']for v in rs))<4,('NO reuse',name)
    for v in writes:
        if v['table'] not in ('projects','issues'):continue
        windows=[(timestamp(s.split('request_started_at=')[1].split()[0]), timestamp(s.split('time=')[1].split()[0])) for s in d.splitlines() if 'method=POST route=/api/v1/'+v['table']+' ' in s and 'status=201 ' in s]
        assert len(windows)==2 and sum(t<=v['ms']+1 and v['ms']<=j+1 for t,j in windows)==1, 'UNKNOWN originating HTTP transactions'
    return writes

def read_receipt(att):
    obj=one(att,'UNKNOWN first-page attachments');assert obj['name']=='dispatch-first-page-v1'
    payload=json.loads(base64.b64decode(obj['base64']));assert 'kind' in payload;return payload

def measured(requests,left,end,intervals):
    return [route for t,route in requests if left<=t<end and not any(a<=t<b for a,b in intervals)]

def need_reuse(rs):
    assert rs and all(x['surviving']>0 and x['openedForget']==0 for x in rs),('lost sessions or opened during forget',sum(x['surviving']==0 for x in rs),sum(x['openedForget'] for x in rs))

def read_result(rs):
    assert rs and all(r['kind']=='load'for r in rs),'UNKNOWN missing first page'
    return sum(r['measured']for r in rs)/sum(r['duration']for r in rs)

prefix='previous/testlogs/packages/dispatch/e2e_cross_build_previous_transport/'
pg=raw[prefix+'test.outputs/b0-previous-postgres.log'].decode();d=raw[prefix+'test.log'].decode(errors='replace')
rejected(lambda:cross(re.sub(r'.*B0_write projects .*\n','',pg,count=1),d),'missing previous-server write')
rejected(lambda:cross(re.sub(r'.*request-obs-a.*connection authorized.*\n|.*connection authorized.*request-obs-a.*\n','',pg),d),'missing primary authorizations')
rejected(lambda:read_receipt([]),'missing load attachment')
raw['omitted/bep.json']=b'\n'.join(l for l in raw['replacement/bep.json'].splitlines() if not ('testResult'in json.loads(l) and json.loads(l)['id']['testResult']['label'].endswith('2047')))
rejected(lambda:matched('omitted'),'missing result')
assert matched('previous') and d.count('✓')==2
writes=cross(pg,d);tsv('cross.tsv',writes);print('cross build',[(v['server'],v['table'],v['session']) for v in writes]);print('cross app auth',Counter(x[2]for x in decode(pg,d)[1].values()))
def check_rows(ids,selection,ran):
    expected=Counter(('chromium','foot-sweep.e2e.ts',s)for s in ids)
    assert expected and expected==Counter(tuple(json.loads(s))for s in selection.splitlines())==Counter(tuple(json.loads(s))for s in ran.splitlines()),'UNKNOWN omitted or duplicate row'
def boundary_control():
    lines=next(t for k,t in raw.items() if k.startswith('replacement/')and k.endswith('.selection.jsonl'))
    rejected(lambda:check_rows([json.loads(s)[2] for s in lines.splitlines()],lines,b'\n'.join(lines.splitlines()[1:])),'missing terminal row')
    assert measured([(10,'ordinary'),(11,'restore'),(12,'before'),(13,'at')],10,13,[(11,12)])==['ordinary','before']
    assert measured([(10,'ordinary'),(11,'restore'),(12,'before'),(13,'at')],10,13,[])==['ordinary','restore','before']
boundary_control()
workers=[]; hook_windows=[];sql_rows=[];identities={}
for arm in ['replacement','current','local-seeds','baseline']:
    for label,rec in sorted(matched(arm).items()):
        num=int(label.split('_')[-1]);base=arm+'/testlogs/packages/dispatch/'+label.split(':')[1]+'/';files=base+'test.outputs/'
        report=one([v for k,v in raw.items() if k.startswith(files+'blob-report/') and k.endswith('.zip')],'UNKNOWN blob')
        titles={};begin={};end={};steps=defaultdict(dict);att=defaultdict(list);logs={}
        for e in events(report):
            p=e.get('params',{});m=e['method']
            if m=='onProject': titles.update(dict(walk(p['project']['suites'])))
            if m=='onTestBegin':begin[p['result']['id']]={**p['result'],'title':titles[p['testId']]}
            if m=='onTestEnd':end[p['result']['id']]=p['result']
            if m=='onAttach':att[p['resultId']]+=p['attachments']
            if m=='onStepBegin':steps[p['resultId']][p['step']['id']]=p['step']
            if m=='onStepEnd':steps[p['resultId']][p['step']['id']]['duration']=p['step']['duration']
        assert begin and begin.keys()==end.keys()==att.keys() and all(v['status']=='passed' for v in end.values())
        ids=set(v['title'] for v in begin.values());assert len(ids)==len(begin)and identities.setdefault(num,ids)==ids
        ran=raw[files+'rows/full-shard-'+str(num)+'.ran.jsonl'];check_rows(ids,ran,ran)
        for i in range(4):
            loc=files+'dispatch-e2e-record/workers/worker-'+str(i)+'/'
            pg=raw[loc+'postgres.log'].decode(errors='replace');d=raw[loc+'dispatch.log'].decode(errors='replace');logged,opened,starts,ends,acq=decode(pg,d)
            assert starts.keys()==ends.keys(), ('UNKNOWN disconnections',starts.keys()-ends.keys())
            requests=[];hooks=[]
            for l in d.splitlines():
                if 'msg="dispatch: request"' not in l:continue
                assert 'request_started_at='in l
                if 'user_agent=node 'not in l:continue
                when=timestamp(re.search('request_started_at=(\\S+)',l)[1]);route=re.search('route=(\\S+)',l)[1]
                requests.append((when,route))
                if route=='/api/v1/database/_test/forget':hooks.append((when,timestamp(re.search('time=(\\S+)',l)[1])))
            logs[i]=logged,starts,ends,acq,requests,hooks
            workers.append(dict(arm=arm,shard=num,worker=i,opens=len(starts),used=len(set(u for t,u in acq)),acquires=len(acq),replacements=d.count('B0_replace'),forget=len(hooks),requests=len(requests)))
        selected=[]
        for rid,z in begin.items():
            i=z['parallelIndex'];logged,starts,ends,acq,requests,hooks=logs[i];duration=end[rid]['duration'];a=z['startTime'];b=a+duration
            intervals=defaultdict(list)
            for s in steps[rid].values():intervals[s['title']].append((s['startTime'],s['startTime']+s['duration']))
            hook=one(intervals['Before Hooks'],'UNKNOWN Before Hooks')[0];payload=read_receipt(att[rid]);kind=payload['kind'];load=payload.get('loadEpochMs');nav=min((t for t,_ in intervals['Navigate']),default=None)
            if kind=='load':assert hook<=nav<=load<=b
            else: assert kind=='unobserved' and nav is None and len(intervals['Set content'])==2 and 'hides its centre' in z['title']
            windows=[r for k,vs in intervals.items() if k.startswith('blockState restore ')for r in vs]
            q=dict(arm=arm,shard=num,worker=i,title=z['title'],start=a,end=b,duration=duration,kind=kind,hook=hook,nav=nav,load=load,measured=load-hook if load else None,beforeNav=nav-hook if nav else None,navLoad=load-nav if load else None,restored=union(windows),wait=union(intervals["blockState wait for the run's states"]),hookMs=union(intervals['Before Hooks']),seedRequests=len(measured(requests,a,load,windows)) if load else None,requestOpens=sum(a<=t<b for t in starts.values()),sessions=len(set(u for t,u in acq if a<=t<b)))
            q['context']=union(intervals['Create context'][:1]);q['page']=union(intervals['Create page'][:1]);q['launch']=union(intervals['Launch browser'][:1]);q['preRestore']=windows[0][0]-hook if windows else None;q['toNav']=nav-windows[0][1] if windows and nav else None
            if windows and load:assert windows[0][1]<=nav and q['wait']<=q['preRestore']
            selected.append(q)
            if not windows:continue
            x,y=one(windows,'UNKNOWN restore');assert hook<=x<=y<=load
            h,j=one([(h,j)for h,j in hooks if x<=h<y],'UNKNOWN actual hook');before={u for ts,u in acq if ts<h};after={u for ts,u in acq if j+1<=ts<b};assert before and after
            hook_windows.append(dict(arm=arm,shard=num,worker=i,start=h,end=j,before=len(before),after=len(after),surviving=len(before&after),openedForget=sum(h<=ts<=j for ts in starts.values()),openedPost=sum(j<ts<b for ts in starts.values()),reused=','.join(sorted(before&after))))
            left,right=one(intervals['restore'],'UNKNOWN SQL step');parts={};dur=[];session=None
            for _,tm,p,u,app,_,line in logged:
                t=epoch(tm)
                if not left-1<=t<=right+1:continue
                if 'restore: ' in line:
                    m=re.search(r'restore: (.+?) (\d+) ms',line)
                    if not m:continue
                    parts[m[1]]=int(m[2]);session=u
                    if m[1]=='the block':stop=t
                if session==u and 'duration: ' in line:dur.append((t,float(line.split('duration: ')[1].split()[0])))
                if 'B0_commit_seen' in line:assert u==session;marker=t
            assert len(dur)>=1 and 'the block' in parts and stop<=dur[0][0]<=marker<=right+1
            sql_rows.append(dict(arm=arm,shard=num,worker=i,session=session,wrap=y-x,quiesce=union(intervals['quiesce']),sql=right-left,pre=stop-parts['the block']-left,body=parts['the block'],lock=parts['lock'],delete=parts['delete'],reload=parts['reload'],sequence=parts['sequences'],toDuration=dur[0][0]-stop,untilMark=marker-dur[0][0],afterMark=right-marker,forget=union(intervals['forget']),fakes=union(intervals['fakes'])))
        rows+=selected;first=min(q['start']for q in selected);last=max(q['end']for q in selected);start=int(rec['testAttemptStartMillisEpoch']);ms=int(rec['testAttemptDurationMillis']);span=last-first;outside=ms-union([(v['start'],v['end'])for v in selected]);testlog=raw[base+'test.log'].decode(errors='replace');setup=re.search('the setup returns (\\d+) ms',testlog)
        shards.append(dict(arm=arm,shard=num,count=len(selected),wall=ms,outside=outside,span=span,bepPre=first-start,bepPost=start+ms-last,setup=int(setup[1]) if setup else 0))
    whole=[v['title']for v in rows if v['arm']==arm]
    allran=b'\n'.join(v.strip()for k,v in raw.items()if k.startswith(arm+'/testlogs/')and k.endswith('.ran.jsonl'))
    selected_lists=[v for k,v in raw.items() if k.startswith(arm+'/testlogs/')and k.endswith('.selection.jsonl')];assert len(selected_lists)==6
    for selection in selected_lists:check_rows(whole,selection,allran)
    wr=[w for w in workers if w['arm']==arm];rs=[q for q in rows if q['arm']==arm];hs=[h for h in hook_windows if h['arm']==arm];sr=[s for s in sql_rows if s['arm']==arm];ts=[v for v in shards if v['arm']==arm]
    assert len(wr)==24 and len(rs)==len(set(r['title']for r in rs))==29 and len(hs)==sum(w['forget']for w in wr)
    if arm=='replacement':
        rejected(lambda:need_reuse(hs),'real pool replacement');rejected(lambda:read_result(rs),'unobserved load')
    if arm=='current':
        need_reuse(hs);assert len(hs)==28 and all(h['openedForget']==0 for h in hs)
        print('split ms', {k:sum(q[k]for q in rs if q['kind']=='load')for k in ['hookMs','launch','wait','preRestore','restored','toNav','context','page','navLoad']})
    dur=sum(q['duration']for q in rs);cond=[q for q in rs if q['kind']=='load'];known=sum(q['measured']for q in cond);wrap=sum(q['restored']for q in cond);wait=sum(q['wait']for q in cond)
    totals=dict(arm=arm,known=len(cond),duration=dur,knownHookLoad=known,lowerPct=round(100*known/dur,3),wrapper=wrap,wait=wait,otherPct=round(100*(known-wrap-wait)/dur,3),navLoad=sum(q['navLoad']for q in cond),maxRequests=max(q['seedRequests']for q in cond),wall=sum(q['wall']for q in ts),setup=sum(q['setup']for q in ts),outside=sum(q['outside']for q in ts),opens=sum(q['opens']for q in wr),used=sum(q['used']for q in wr),inRow=sum(q['requestOpens']for q in rs),acquires=sum(q['acquires']for q in wr),forced=sum(q['replacements']for q in wr),forget=len(hs),anyReuse=sum(q['surviving']>0 for q in hs),opensForget=sum(q['openedForget']for q in hs),post=sum(q['openedPost']for q in hs))
    arms.append(totals);print(totals)
    if sr:print('medians', {k:median(s[k] for s in sr) for k in list(sr[0].keys())[4:]})
for name,values in [('observer-rows',rows),('observer-workers',workers),('observer-shards',shards),('observer-hooks',hook_windows),('observer-sql',sql_rows),('observer-arms',arms)]:tsv(name+'.tsv',values)
