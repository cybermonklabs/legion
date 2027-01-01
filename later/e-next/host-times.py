import json,sys,glob,os
from datetime import datetime
d=sys.argv[1]; press=int(sys.argv[2]); case=sys.argv[3]
def ms(t):
    if isinstance(t,(int,float)): return int(t)
    return int(datetime.fromisoformat(t.replace('Z','+00:00')).timestamp()*1000)
base=glob.glob(d+'/evidence/*/pi/stop/*/'+case)[0]
for line in open(base+'/final-journal.jsonl',errors='replace'):
    try: o=json.loads(line)
    except Exception: continue
    t=o.get('timestamp')
    if t is None: continue
    r=ms(t)-press
    if r<-400: continue
    m=o.get('message') or {}
    c=m.get('content') if m else o.get('content') or o.get('data')
    print('journal',r,o.get('type'),o.get('customType') or m.get('role') or '',m.get('stopReason') or '',(ms(m['timestamp'])-press) if m.get('timestamp') else '',json.dumps(c)[:150])
n=0
for line in open(base+'/final-output.log',errors='replace'):
    try: o=json.loads(line)
    except Exception: continue
    if o.get('type') in('agent_start','agent_end','turn_start','turn_end'): print('out',o['type'],o.get('willContinue'),o.get('awaitingAsyncWork'),[x.get('stopReason') for x in (o.get('messages') or [])][-1:], (ms(o['message']['timestamp'])-press) if (o.get('message') or {}).get('timestamp') else '')
n=0
for line in open(glob.glob(d+'/evidence/*/model-requests.jsonl')[0],errors='replace'):
    try: o=json.loads(line)
    except Exception: continue
    if n==0: print('keys',list(o)[:14]); n=1
    at=o.get('at')
    if isinstance(at,(int,float)) and -3000<at-press<6000: print('model',at-press,{k:(v if not isinstance(v,(list,dict,str)) else str(v)[:60]) for k,v in o.items() if k not in('body','at','messages')})
