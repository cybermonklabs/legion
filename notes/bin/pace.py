"""usage: pace.py <log>...: the pace of the key fill's steps in each run of the worker-alone case, and that of what the change does not touch"""
import re,sys
from datetime import datetime
def at(s): return datetime.fromisoformat(s[:26])
for p in sys.argv[1:]:
    cur=[]; runs=[]; boot=None
    for l in open(p,errors='replace'):
        m=re.search(r'"time":"([^"Z]+)Z"',l)
        if not m: continue
        if '"message":"dispatch: jobs"' in l and 'key fill, ' in l:
            if cur: runs.append((boot,cur))
            cur=[]; boot=at(m[1])
        if '"message":"dispatch: key fill"' in l:
            s=re.search(r'"step":"([^"]+)"',l); cur.append((at(m[1]),s[1]))
    if cur: runs.append((boot,cur))
    for boot,c in runs:
        if len(c)<100: continue
        d=[(b[0]-a[0]).total_seconds() for a,b in zip(c,c[1:])]; d2=sorted(d)
        slow=sorted(((x,c[i+1][1]) for i,x in enumerate(d)),reverse=True)[:4]
        print(p.split('/')[-1][-22:],'steps',len(c),'first to last %.1f s'%(c[-1][0]-c[0][0]).total_seconds(),'median step %.0f ms'%(1000*d2[len(d2)//2]),'boot to first %.1f s'%(c[0][0]-boot).total_seconds() if boot else '','longest',[(round(x,2),n) for x,n in slow])
