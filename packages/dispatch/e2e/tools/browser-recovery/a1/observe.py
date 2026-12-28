from decimal import Decimal
import sys, json, re, base64, datetime, collections, statistics
from pathlib import Path
from zipfile import ZipFile
NAME='dispatch-first-page-v1'
def one(xs):
    assert len(xs)==1,('UNKNOWN expected one receipt', len(xs));return xs[0]
def load_events(path):
    with ZipFile(one(list((path/'blob-report').glob('*.zip'))))as z:return [json.loads(line) for line in z.read('report.jsonl').splitlines()]
def walk(entries):
    for e in entries:
        if 'testId'in e:yield e['testId'],e['title']
        else: yield from walk(e.get('entries',[]))
def cases(events):
    titles={};start={};ends={};markers=collections.defaultdict(list);steps=collections.defaultdict(dict)
    for e in events:
        p=e.get('params') or {};m=e['method']
        if m=='onProject':titles.update(walk(p['project']['suites']))
        if m=='onTestBegin':
            b=p['result'];assert b['id'] not in start and b['retry']==0;start[b['id']]=(b,p['testId'])
        if m=='onTestEnd':
            rid=p['result']['id'];assert rid not in ends and start[rid][1]==p['test']['testId'];ends[rid]=p['result']
        if m=='onAttach':markers[p['resultId']].extend((p['testId'],a)for a in p['attachments']if a['name']==NAME)
        if m=='onStepBegin':steps[p['resultId']][p['step']['id']]=p['step'].copy()
        if m=='onStepEnd':steps[p['resultId']][p['step']['id']]['duration']=p['step']['duration']
    assert start and start.keys()==ends.keys() and markers.keys()<=start.keys();rs=[]
    for rid,(b,tid)in start.items():
        assert ends[rid]['status']=='passed';testid,receipt=one(markers[rid]);assert testid==tid and receipt['contentType']=='application/json'
        payload=json.loads(base64.b64decode(receipt['base64'],validate=True));kind=payload['kind'];load=payload.get('loadEpochMs');page=payload.get('page');startMs=b['startTime'];end=startMs+ends[rid]['duration']
        ss=list(steps[rid].values());hook=one([s['startTime']for s in ss if s['title']=='Before Hooks'and not s.get('parentStepId')]);last=one([s['startTime'] for s in ss if s['title']=='After Hooks'and not s.get('parentStepId')]);assert startMs<=hook<=last, 'UNKNOWN hook order'
        if kind=='load':assert hook<=load<last and page.startswith('/'), 'UNKNOWN load outside hook window'
        wins=[(s['startTime'],s['startTime']+s['duration'])for s in ss if s['title'].startswith('blockState restore ')]
        rs.append(dict(id=rid,title=titles[tid],worker=b['parallelIndex'],start=startMs,end=end,hook=hook,last=last,kind=kind,page=page,load=load,restores=wins,steps=ss))
    return rs
def calls(row,requests):
    if row['kind']!='load':raise ValueError('UNKNOWN '+row['kind'])
    return [label for t,label in requests if row['hook']<=t<row['load'] and not any(a<=t<b for a,b in row['restores'])]
def server(log):
    rows=[];total=0
    for line in log.splitlines():
        if 'msg="dispatch: request"' not in line:continue
        start=re.search(r' request_started_at=(\S+)',line);assert start,'UNKNOWN request start';total+=1
        if 'user_agent=node ' in line:
            stamp=re.fullmatch(r'(.+T\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?(Z|[+-]\d\d:\d\d)',start[1]);assert stamp,'UNKNOWN invalid server time'
            at=datetime.datetime.fromisoformat(stamp[1]+stamp[3].replace('Z','+00:00'))
            tm=int(at.timestamp())*1000+Decimal('0.'+(stamp[2] or '0'))*1000
            rows.append((tm,re.search(r' route=(\S+)',line)[1]))
    assert total>0, 'UNKNOWN empty server log';return rows
