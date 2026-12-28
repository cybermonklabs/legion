# lostowner.py <migrations dir>: each function that a file writes again without the owner's rights or the search_path that an earlier file gave it.
import re,os,sys
D=sys.argv[1]+'/'; base='20261222175100_baseline.up.sql'
state={}; n=0
norm=lambda n:n.replace('"','').replace('public.','')
create=re.compile(r'(?i)\bcreate (?:or replace )?function\s+([\w."]+)\s*\(')
quote=re.compile(r'\$\w*\$')
alter=re.compile(r'(?i)\balter function\s+([\w."]+)\s*\([^;]*?\)\s*([^;]*);')
for f in sorted(x for x in os.listdir(D) if x.endswith('.up.sql') and x>=base):
    s=re.sub(r'--[^\n]*','',open(D+f).read()); ev=[]; at=0
    while True:
        m=create.search(s,at)
        end=m.start() if m else len(s)
        for a in alter.finditer(s,at,end):
            t=a[2].lower(); ev.append((a.start(),norm(a[1]),'security definer' in t,'set search_path' in t,'alter'))
        if not m: break
        q=quote.search(s,m.end())
        if not q: at=m.end(); continue
        close=s.find(q[0],q.end()); stop=s.find(';',close+len(q[0]))
        head=(s[m.end():q.start()]+' '+s[close+len(q[0]):stop]).lower()
        ev.append((m.start(),norm(m[1]),'security definer' in head,'search_path' in head,'create')); at=stop
    for _,name,d,p,k in ev:
        o=state.get(name,(False,False,'')); n+=1
        if k=='create':
            if (o[0] and not d) or (o[1] and not p): print('loses',name,'at',f[:70],'| had definer',o[0],'path',o[1],'by',o[2][:60],'| now',d,p)
            state[name]=(d,p,f)
        else: state[name]=(o[0] or d,o[1] or p,f)
print('read',n,'writes of',len(state),'functions')
final=[k for k,v in state.items() if v[0] and not v[1]]; print('owner-run without a fixed path at the end:',final[:10])
