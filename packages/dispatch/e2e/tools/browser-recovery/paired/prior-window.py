import sys,tarfile,csv,re,zipfile,io,json,datetime,base64,collections,hashlib
from pathlib import Path
from decimal import Decimal
archive,ledger,target=map(Path,sys.argv[1:]); raw={}
assert hashlib.sha256(archive.read_bytes()).hexdigest()=='626861136a96cce1bbcaccc358be0716f84c3eb3fea5b6f966c212799fb889d3'
with tarfile.open(archive) as tf:
    for item in tf:
        if not item.isfile() or not item.name.endswith(('dispatch.log','.zip')) or 'e2e_full_shard_' not in item.name:continue
        raw[item.name]=tf.extractfile(item).read()
logs={};spans={};meta={};count=0
for path,body in raw.items():
    match=re.search('^mainwatch/([^/]+)/.*/e2e_full_shard_(\\d+)/',path);assert match;arm,num=match.groups()
    if path.endswith('dispatch.log'):
        worker=re.search(r'worker-(\d+)',path)[1];requests=[];seen=0
        for l in body.decode(errors='replace').splitlines():
            if 'msg="dispatch: request"' not in l:continue
            seen+=1
            when=re.search(r' request_started_at=(\S+)',l)[1]
            assert when.endswith('Z')
            sec,_,frac=when[:-1].partition('.')
            t=1000*int(datetime.datetime.fromisoformat(sec+'+00:00').timestamp())+1000*Decimal('0.'+frac)
            if 'user_agent=node ' in l: requests.append((t,re.search(r' route=(\S+)',l)[1]))
        assert seen and (arm,num,worker)not in logs
        logs[arm,num,worker]=requests;count+=seen
        continue
    ev=[json.loads(l)for l in zipfile.ZipFile(io.BytesIO(body)).read('report.jsonl').splitlines()];chosen={};done={};windows=collections.defaultdict(list);markers=collections.defaultdict(list)
    for e in ev:
        p=e.get('params') or {};m=e['method']
        if m=='onTestBegin':
            b=p['result'];chosen[b['id']]=(arm,num,str(b['parallelIndex']),str(b['startTime']))
        if m=='onStepBegin'and p['step']['title'].startswith('blockState restore '):windows[p['resultId']].append((p['step']['startTime'],p['step']['id']))
        if m=='onStepEnd':done[p['step']['id']]=p['step']['duration']
        if m=='onAttach':markers[p['resultId']].extend(json.loads(base64.b64decode(a['base64']))for a in p['attachments'] if a['name']=='dispatch-first-page-v1')
    for ident,key in chosen.items():
        assert key not in spans and len(markers[ident])==1
        spans[key]=[(t,t+done[step])for t,step in windows[ident]];meta[key]=markers[ident][0]
assert len(spans)==116 and len(logs)==96
out=[];sums=collections.defaultdict(collections.Counter);dups=collections.defaultdict(collections.Counter)
for row in csv.DictReader(ledger.open(),delimiter='\t'):
    k=tuple(row[n]for n in ['arm','shard','worker','start']);arm=k[0];s=sums[arm];wins=spans.pop(k);m=meta[k];s['rows']+=1
    if not row['load']:
        assert m['kind']=='unobserved';s['unknown']+=1;continue
    a,h,b=map(int,[k[-1],row['hook'],row['load']]);assert m['loadEpochMs']==b and a<=h<=b
    visible=[(t,r)for t,r in logs[k[:3]]if a<=t<b and not any(u<=t<v for u,v in wins)]
    counted=[r for t,r in visible if h<=t];old=int(row['seedRequests']);assert old==len(visible)
    s['preHook']+=old-len(counted);s['requests']+=len(counted);s['max']=max(s['max'],len(counted));s['startBeforeHook']+=int(a<h);s['hookDelay']+=h-a
    if counted:dups[arm][m['page'],tuple(sorted(collections.Counter(counted).items()))]+=1
    out.append(dict(arm=arm,shard=k[1],worker=k[2],title=row['title'],start=a,hook=h,load=b,prior=old,counted=len(counted),excluded=old-len(counted)))
assert not spans and len(out)==112
with target.open('w')as f:
    writer=csv.DictWriter(f,fieldnames=list(out[0]),delimiter='\t');writer.writeheader();writer.writerows(out)
print('worker logs',len(logs),'server requests',count,'measured rows',len(out));
for arm,s in sums.items():print(arm,dict(s),'duplicateRows',sum(n for n in dups[arm].values()if n>1))
