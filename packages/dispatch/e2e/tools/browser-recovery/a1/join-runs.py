import io,sys,csv,json,tarfile,zipfile,collections,re,datetime
from pathlib import Path
from collections import Counter,defaultdict
first,archive,save=map(Path,sys.argv[1:]); output={};data=[];rows=[];problems=[]
with tarfile.open(archive) as t:
 for m in t:
  if m.isfile()and m.name.endswith(('.log','.json','.jsonl','.zip','/exit','/errors','.txt')):output[m.name.removeprefix('mainwatch/')]=t.extractfile(m).read()
with tarfile.open(first)as t:
 for m in t:
  name=m.name.removeprefix('mainwatch/')
  if m.isfile() and (name.startswith('base/') or name=='graph.log' or name=='summary.log'):
   if name=='summary.log':
    output[name]=t.extractfile(m).read()+b'\n'+output.get(name,b'')
   else:
    assert name not in output,('duplicate',name);output[name]=t.extractfile(m).read()
def one(xs):
 if len(xs)!=1:raise ValueError(('UNKNOWN expected one, saw',len(xs)))
 return xs[0]
def text(key):return output[key].decode(errors='replace')
def startms(s):return round(datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000)
def duration(b):return round(float(b['testAttemptDuration'][:-1])*1000) if 'testAttemptDuration' in b else int(b['testAttemptDurationMillis'])
def match(a,b,who):
 if not a or not b or Counter(a)!=Counter(b):raise ValueError((who,'missing',list((Counter(a)-Counter(b)).items())[:3],'added',list((Counter(b)-Counter(a)).items())[:3]))
def negative(a,who):
 if not a:raise ValueError('UNKNOWN blank '+who)
 try:match(a,a[1:],who)
 except ValueError as e: print('CONTROL',str(e)[:134]);return
 raise AssertionError('missed '+who)
def entries(es,keys):
 for e in es:
  path=keys+[e['title']] if e.get('title')else keys
  if 'testId'in e:yield e['testId'],tuple(path)
  else: yield from entries(e.get('entries',[]),path)
def readlist(root,ext):return [tuple(json.loads(l))for l in text(one([k for k in output if k.startswith(root+'rows/')and k.endswith(ext)])).splitlines()]
def printtable(label,records):
 if records:
  with(save/(label+'.tsv')).open('w')as f:
   writer=csv.DictWriter(f,fieldnames=list(records[0]),delimiter='\t');writer.writeheader();writer.writerows(records)
 else:problems.append('UNKNOWN '+label)
if 'errors'in output:print('driver failures',text('errors'))
for file in ('graph.log','load-window.log'):
 if file in output:print(file,text(file)[:1740])
if 'population.json'in output and 'all.txt' in output and 'multi.txt' in output:
 pop=json.loads(text('population.json'));index={q['label']:q for q in pop['targets']};labels=text('all.txt').splitlines();multi=text('multi.txt').splitlines();negative(labels,'lost label');match(labels,list(index),'index');assert multi and set(multi)<=index.keys();print('population targets',len(labels),'specs',len(pop['specs']),'multiprocess',len(multi),'cross-build',sum('cross_build_previous' in x for x in labels),'parallel',sum(':e2e_spec_'in x for x in labels))
 if not all(all(f.endswith('.e2e.ts')for f in x['specs']) for x in index.values()):problems.append('index helper entry')
 for ln in multi:
  if 'two_builds_' in ln and index[ln]['specs']!=['e2e/two-builds.multiprocess.e2e.ts']: problems.append(('two builds',ln,index[ln]))
 print('two builds',[(ln,index[ln]['specs'])for ln in multi if 'two_builds_'in ln])
else:problems.append('UNKNOWN complete index')
summary=text('summary.log');print('recorded trees',[s for s in summary.splitlines()if 'source 'in s or 'composite' in s][:5]);armrows={};selected=defaultdict(dict);slotted=defaultdict(list);verified_control=False
for arm in ['base','prebuilt','fresh-init','match','recovered','load']:
 try:
  supplied=one([s for s in summary.splitlines()if s.startswith('ARM '+arm+' ')]).split()[2:];assert supplied
  events=[json.loads(line)for line in text(arm+'/bep.json').splitlines()];attempts=[(e['id']['testResult']['label'],e['testResult'])for e in events if 'testResult'in e];match(supplied,[label for label,_ in attempts],'labels-'+arm);assert attempts
 except Exception as e:problems.append((arm,'UNKNOWN',repr(e)));continue
 armrows[arm]=[]
 for lab,r in attempts:
  label=lab.split(':')[1];cached=r.get('cachedLocally') or r.get('executionInfo',{}).get('cachedRemotely');total=duration(r);status=r['status'];folder=arm+'/testlogs/packages/dispatch/'+label+'/test.outputs/'
  metric=dict(arm=arm,label=label,status=status,targetMs=total,cached=bool(cached),rows='UNKNOWN',rowMs='UNKNOWN',startMs='UNKNOWN',pwPreRowMs='UNKNOWN',outsideMs='UNKNOWN',pgReady='UNKNOWN',logs='UNKNOWN',timestampOverlap='UNKNOWN')
  if cached or status!='PASSED':problems.append((arm,label,status,'cached',cached))
  try:
   files=one([k for k in output if k.startswith(folder+'blob-report/')and k.endswith('.zip')]);events=[json.loads(l)for l in zipfile.ZipFile(io.BytesIO(output[files])).read('report.jsonl').splitlines()];selectedrows=readlist(folder,'.selection.jsonl');placed=readlist(folder,'.ran.jsonl');assert selectedrows and placed
   identity={};begun={};ended={}
   for e in events:
    p=e.get('params')or{};m=e['method']
    if m=='onProject':proj=p['project'];identity.update(entries(proj['suites'],[proj['name']]))
    if m=='onTestBegin':
     x=p['result'];assert x['id']not in begun;begun[x['id']]=(p['testId'],x)
    if m=='onTestEnd':
     x=p['result'];assert x['id']not in ended and begun[x['id']][0]==p['test']['testId'];ended[x['id']]=x
   assert ended and begun.keys()==ended.keys();terminal=[identity[begun[rid][0]]for rid in ended]
   if not verified_control:negative(terminal,'missing terminal row');verified_control=True
   match(placed,terminal,'terminal')
   for f in set(t[1]for t in selectedrows):
    ids=[t for t in selectedrows if t[1]==f];match(ids,selected[arm].setdefault(f,ids),'shard selection');slotted[(arm,f)].extend(t for t in terminal if t[1]==f)
   armrows[arm].extend(terminal);starts=[];sumrow=0;spans=[]
   for rid,x in ended.items():
    tid,b=begun[rid];name=identity[tid];elapsed=x['duration'];start=b['startTime'];outcome=x['status'];assert b['retry']==0
    if outcome!='skipped':starts.append(start);sumrow+=elapsed;spans.append((start,start+elapsed))
    rows.append(dict(arm=arm,label=label,project=name[0],spec=name[1],title=' › '.join(name[2:]),worker=b['parallelIndex'],status=outcome,duration=elapsed))
   first=min(starts);covered=0;cut=0
   for a,b in sorted(spans):covered+=max(0,b-max(a,cut));cut=max(b,cut)
   begin=startms(r['testAttemptStart']) if 'testAttemptStart'in r else int(r['testAttemptStartMillisEpoch']);pw=one([e['params']['result']for e in events if e['method']=='onEnd']);filelog=text(arm+'/testlogs/packages/dispatch/'+label+'/test.log');playlog=text(folder+'dispatch-e2e-record/playwright-log.txt') if folder+'dispatch-e2e-record/playwright-log.txt'in output else filelog
   ready=re.findall(r"startup phase (\d+\.\d+) stack \d+'s Postgres files ready",playlog);logs=[path for path in output if path.startswith(folder+'dispatch-e2e-record/workers/')and path.endswith('/dispatch.log')];metric.update(rows=len(terminal),rowMs=sumrow,startMs=first-begin,pwPreRowMs=first-pw['startTime'],outsideMs=total-covered,pgReady=round(1000*max(map(float,ready)))-begin if ready else '',logs=len(logs),timestampOverlap=bool(max(y for _,y in spans)>begin+total))
   if '_stub'not in label and not logs:problems.append((arm,label,'UNKNOWN no worker log'))
  except Exception as e: problems.append((arm,label,'unreadable reports',repr(e)[:500]))
  data.append(metric);print(*metric.values())
for (arm,f),ids in slotted.items():
 try:match(selected[arm][f],ids,'split union '+arm+' '+f)
 except ValueError as e:problems.append(str(e))
for a,b in [('base','match'),('fresh-init','prebuilt'),('prebuilt','load')]:
 try:
  match(armrows[a],armrows[b],a+' vs '+b);print('matched row identities',a,b,len(armrows[a]))
 except Exception as e:problems.append(('UNMATCHED',str(e)))
for arm in armrows:
 group=[r for r in data if r['arm']==arm];print('arm',arm,len(group),'total attempt ms',sum(r['targetMs']for r in group))
 if group and all(type(r['rowMs'])is int for r in group):
  print('rows',sum(r['rows']for r in group),'reported row ms',sum(r['rowMs']for r in group),'outside ms',sum(r['outsideMs']for r in group),'startup over budget',sum(r['startMs']>(2000 if '_stub' in r['label'] else 5000)for r in group))
printtable('receipt-targets',data);printtable('receipt-rows',rows);print('problems',len(problems),problems[:8]);sys.exit(1 if problems or 'errors' in output else 0)
