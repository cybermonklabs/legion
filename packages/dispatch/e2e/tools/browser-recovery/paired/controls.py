from pathlib import Path
from zipfile import ZipFile
import sys,json,base64,copy
from observe import *
dir=Path(sys.argv[1]);events=load_events(dir)
info=json.loads((dir/'witness.json').read_text())
first=next(v for k,v in info['rows'].items()if 'measures the first load' in k)
row=next(r for r in cases(events) if r['id']==first['resultId'])
def fail(label,action):
    try:action()
    except (ValueError, AssertionError) as e:print('REJECTED',label,e);return
    raise RuntimeError('false pass '+label)
start=row['start'];hook=row['hook'];load=row['load'];gap=first['gap'];cross=gap['crossing'];after=gap['after'];done=gap['completed']
assert hook<=gap['before']<=cross<load<=after<=done
assert row['page']=='/issues/:id/spec'
req=[(hook-0.1,'pre-hook'),(hook,'at hook'),(gap['before'],'before'),(cross,'crossing'),(load,'at load'),(after,'after')]
want=['at hook','before','crossing']
def expect(v): assert v==want, v
fail('test start instead of hook',lambda:expect(calls({**row,'hook':min(start,hook-1)},req)))
fail('completion instead of start',lambda:expect(calls(row,[(done if route=='crossing'else t,route) for t,route in req])))
fail('commit-only instead of load',lambda:expect(calls({**row,'load':gap['before']},req)))
fail('missing receipt',lambda:cases([s for s in events if not(s['method']=='onAttach' and s['params']['resultId']==row['id'] and any(a['name']==NAME for a in s['params']['attachments']))]))
fail('ambiguous or synthetic page',lambda:calls(next(v for v in cases(events) if v['kind']=='unobserved'),req))
fail('missing server request start',lambda:server('msg="dispatch: request" route=/api/v1/issues user_agent=node status=200 elapsed_ms=1'))
expect(calls(row,req));assert calls({**row,'restores':[(cross,load)]},[(cross,'restore'),(load,'after')])==[]
from datetime import datetime,timezone
def logged(ns,name):
    stamp=datetime.fromtimestamp(ns//10**9,timezone.utc).strftime('%Y-%m-%dT%H:%M:%S')+f'.{ns%10**9:09d}Z'
    return f'msg="dispatch: request" route=/{name} user_agent=node status=200 request_started_at={stamp}'
actual=server('\n'.join(logged(t,name)for t,name in [(hook*10**6-1,'early'),(hook*10**6,'at-hook'),(cross*10**6,'spans-load'),(load*10**6-1,'last'),(load*10**6,'late')]))
assert calls(row,actual)==['/at-hook','/spans-load','/last'],actual
print('CONTROL OK' ,json.dumps({'firstHook':hook,'load':load,'page':row['page'],'received':gap,'included':calls(row,req),'attempts':len(info['rows']),'controls':info['controls']}))
