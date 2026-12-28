import base64,collections,csv,datetime,io,json,re,sys,tarfile,zipfile
from decimal import Decimal as D
from pathlib import Path
from xml.etree import ElementTree as ET
first,second,out=map(Path,sys.argv[1:]); files={}; audit=[]; selected={}; placed=collections.defaultdict(list); terminal=collections.defaultdict(list); traces=[]; loads=[]
for path,arms in [(first,['base']),(second,['fresh-init','prebuilt','match','recovered','load'])]:
 with tarfile.open(path)as f:
  for m in f:
   name=m.name.removeprefix('mainwatch/')
   if m.isfile()and name.split('/')[0] in arms:
    assert name not in files;files[name]=f.extractfile(m).read()
def only(xs):
 assert len(xs)==1,('UNKNOWN',len(xs));return xs[0]
def date_ms(s):return round(datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000)
def save(name,rows):
 assert rows,'UNKNOWN '+name
 with(out/(name+'.tsv')).open('w')as f:
  w=csv.DictWriter(f,fieldnames=list(rows[0]),delimiter='\t');w.writeheader();w.writerows(rows)
def same(a,b):
 assert a and b and collections.Counter(a)==collections.Counter(b),('different',len(a),len(b))
def stamp(s):
 a,b=s.removesuffix('Z').split('.');return date_ms(a+'Z')+D('0.'+b)*1000
def load_windows(events,body):
 requests=[l for l in body.splitlines() if 'msg="dispatch: request"' in l];assert requests and all('request_started_at=' in l for l in requests)
 timed=[(stamp(re.search(r' request_started_at=(\S+)',l)[1]),re.search(r' route=(\S+)',l)[1])for l in requests if ' user_agent=node 'in l];assert timed
 begins={};ends={};steps=collections.defaultdict(list);receipts=collections.defaultdict(list)
 for e in events:
  p=e.get('params',{});ty=e['method']
  if ty=='onTestBegin':
   x=p['result'];assert x['parallelIndex']==0 and x['retry']==0 and x['id']not in begins;begins[x['id']]=p['testId']
  elif ty=='onStepBegin':steps[p['resultId']].append(p['step'])
  elif ty=='onAttach':
   for a in p['attachments']:
    if a['name']=='dispatch-first-page-v1':assert begins[p['resultId']]==p['testId'];receipts[p['resultId']].append(json.loads(base64.b64decode(a['base64'])))
  elif ty=='onTestEnd':
   x=p['result'];assert x['status']=='passed' and x['id']not in ends;ends[x['id']]=x['duration']
 assert len(begins)>0 and begins.keys()==ends.keys()==receipts.keys()
 for rid,tid in begins.items():
  before=only([s['startTime']for s in steps[rid] if s['title']=='Before Hooks'and not s.get('parentStepId')]);after=only([s['startTime']for s in steps[rid] if s['title']=='After Hooks'and not s.get('parentStepId')]);assert not any(s['title'].startswith('blockState restore ')for s in steps[rid]);receipt=only(receipts[rid]);assert receipt['kind']=='load'and before<=receipt['loadEpochMs']<after;time=receipt['loadEpochMs'];req=[route for start,route in timed if before<=start<time];navs=[s['startTime']for s in steps[rid]if s['title'].startswith('Navigate')and before<=s['startTime']<time];nav=min(navs) if navs else None
  loads.append(dict(testId=tid,attempt=rid,hook=before,load=time,chargedMs=time-before,durationMs=ends[rid],navigate=nav or 'UNKNOWN',navToLoadMs=time-nav if nav else 'UNKNOWN',calls=len(req),routes=json.dumps(collections.Counter(req),sort_keys=True)))
for arm in ('base','fresh-init','prebuilt','match','recovered','load'):
 ev=[json.loads(s)for s in files[arm+'/bep.json'].splitlines()];inv=only([e['started']for e in ev if 'started'in e]);end=only([e['finished']for e in ev if 'finished'in e]);attempts=[(e['id']['testResult']['label'],e['testResult'])for e in ev if 'testResult'in e];assert attempts
 for lab,result in attempts:
  name=lab.split(':')[-1];r=arm+'/testlogs/packages/dispatch/'+name+'/';root=r+'test.outputs/';log=files[r+'test.log'].decode(errors='replace');now={n:b for n,b in files.items()if n.startswith(root)}
  def phase(token):
   times=[int(D(s)*1000)for s,desc in re.findall(r'^startup phase (\d+\.\d+) (.+)$',log,re.M) if token in desc];return max(times) if times else None
  def rows(s):
   members=[x for n,x in now.items()if n.endswith('.'+s+'.jsonl')];return [tuple(json.loads(l))for l in only(members).splitlines()] if members else []
  sel,ran=rows('selection'),rows('ran');assert bool(sel)==bool(ran)
  for spec in {row[1]for row in sel}:
   ids=[row for row in sel if row[1]==spec];same(ids,selected.setdefault((arm,spec),ids));placed[arm,spec].extend(row for row in ran if row[1]==spec)
  cfg=phase('loaded its config');start=phase('global setup begin');ready=phase('Postgres files ready');finish=phase('global setup end');attemptStart=int(result['testAttemptStartMillisEpoch']);duration=int(result['testAttemptDurationMillis']);blobs=[b for k,b in now.items()if '/blob-report/'in k and k.endswith('.zip')];timeout=re.findall(r'-- Test timed out at (.*?) UTC --',log);passes=len(re.findall('^  [✓✔] ',log,re.M));sec=only([int(x)for n,x in now.items()if n.endswith('.seconds')]);rec=dict(arm=arm,label=name,status=result['status'],strategy=result['executionInfo']['strategy'],bazelMs=duration,suiteShellSeconds=sec,selected=len(sel)or'UNKNOWN',placed=len(ran)or'UNKNOWN',completedWithBlob='UNKNOWN',passLines=passes,pgMs=(ready-start)if ready and start else 'UNKNOWN',globalSetupMs=(finish-start)if finish and start else 'UNKNOWN',firstRowAfterConfigMs='UNKNOWN',reportedEndBeforeLastRowByMs='UNKNOWN',pwWithinInvocation='UNKNOWN',invocation=inv['uuid']);audit.append(rec)
  assert not result.get('cachedLocally') and not result['executionInfo'].get('cachedRemotely')
  if result['status']=='PASSED':
   assert not timeout and ran and sel;events=[json.loads(l)for l in zipfile.ZipFile(io.BytesIO(only(blobs))).read('report.jsonl').splitlines()];pw=only([e['params']['result']for e in events if e['method']=='onEnd']);begun={e['params']['result']['id']:e['params']['result']['startTime']for e in events if e['method']=='onTestBegin'};ended={e['params']['result']['id']:e['params']['result']for e in events if e['method']=='onTestEnd'};assert begun.keys()==ended.keys()and len(ended)==len(ran)and all(e['status']=='passed'for e in ended.values());xml=ET.fromstring(files[r+'test.xml']);assert len(xml.findall('.//testcase'))==len(ran);assert not xml.findall('.//failure');firstrow=min(begun.values());last=max(t+ended[i]['duration']for i,t in begun.items());assert int(inv['startTimeMillis'])<=pw['startTime']<=firstrow<=last<=pw['startTime']+pw['duration']<=int(end['finishTimeMillis']);rec.update(completedWithBlob=len(ended),firstRowAfterConfigMs=(firstrow-cfg)if cfg else 'UNKNOWN',reportedEndBeforeLastRowByMs=last-(attemptStart+duration),pwWithinInvocation=True)
   for row in ran:terminal[arm,row[1]].append(row)
   if arm=='load':load_windows(events,now[root+'dispatch-e2e-record/workers/worker-0/dispatch.log'].decode())
  else:
   assert result['status']=='TIMEOUT' and not blobs and len(timeout)==1
   for n,x in now.items():
    if not n.endswith('/trace.zip'):continue
    events=[json.loads(l)for l in zipfile.ZipFile(io.BytesIO(x)).read('test.trace').splitlines()];before={t['callId']:t for t in events if t['type']=='before'};after={t['callId']:t for t in events if t['type']=='after'};elapsed,key=max((round(after[k]['endTime']-s['startTime']),k)for k,s in before.items()if k in after);traces.append(dict(target=name,trace=n.split('/')[-2],pending=json.dumps([q['title']for k,q in before.items()if k not in after]),longest=before[key]['title'],longestMs=elapsed))
   if name.endswith('editor_flush_part_1'):
    x=only([x for x in now[root+'dispatch-e2e-record/workers/worker-0/dispatch.log'].decode().splitlines()if 'hold-persistence' in x and 'status=204 'in x]);accepted=date_ms(x.split()[0].split('=')[-1]);stop=date_ms(timeout[0].replace(' ','T')+'Z');print('45 s hold accepted',x.split()[0],'cancellation recorded',timeout[0],'gap ms at printed precision',stop-accepted);assert 0<stop-accepted<44000
print('test attempts',collections.Counter(r['status']for r in audit),'strategies',collections.Counter(r['strategy']for r in audit));print('fully reported attempts with last row after BEP end',sum(1 for x in audit if x['pwWithinInvocation']==True and x['reportedEndBeforeLastRowByMs']>0))
main=[x for (a,s),r in selected.items()if a=='base'for x in r];changes=[x for (a,s),r in selected.items()if a=='match'for x in r];assert main and changes
try:same(main,changes[1:]);raise RuntimeError('omitted row accepted')
except AssertionError as e:print('CONTROL withheld selection',e)
same(main,changes);print('same main and candidate total selection',len(main));scope=[]
for (arm,spec),rs in selected.items():
 p=placed[arm,spec];done=terminal[arm,spec];assert not collections.Counter(p)-collections.Counter(rs) and not collections.Counter(done)-collections.Counter(p);scope.append(dict(arm=arm,spec=spec,selection=len(rs),knownPlacement=len(p),reportedCompletion=len(done),missingPlacement=len(rs)-len(p),missingBlob=len(rs)-len(done)));print(*scope[-1].values())
 if arm=='match' and len(p)<len(rs):print('unobserved placements',list((collections.Counter(rs)-collections.Counter(p)).elements()))
print('actual setup',sum(q['chargedMs'] for q in loads),'of',sum(q['durationMs'] for q in loads),'calls',[q['calls']for q in loads]);save('phase-evidence',audit);save('scope-evidence',scope);save('load-evidence',loads);save('partial-traces',traces)
