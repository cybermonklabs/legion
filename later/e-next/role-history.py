import json,os,sys
rows=[]
for r in os.listdir('.'):
    if not r.startswith('run-'): continue
    try: jobs=os.listdir(r)
    except OSError: continue
    for j in jobs:
        if 'role' not in j: continue
        p=f'{r}/{j}/evidence/handled-loaded-role-resume/verdicts.jsonl'
        if not os.path.exists(p): continue
        for l in open(p):
            e=json.loads(l); s=str(e.get('reason') or '')
            rows.append((e.get('startedAt') or 0,r[4:],j[7:],e.get('verdict') or ('refused' if 'boundary' in s else 'fail'),s[:150].replace('\n',' ')))
import time
for x in sorted(rows): print(time.strftime('%d %H:%M',time.gmtime(x[0]/1000)),*x[1:])
