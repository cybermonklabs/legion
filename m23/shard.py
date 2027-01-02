import re,sys
t=open(sys.argv[1]).read(); ns={}
exec(compile(t,'g','exec'),ns)
for name in ('BROWSER_REAL_GROUPS','BROWSER_STUB_GROUPS'):
    for i,g in enumerate(ns[name]):
        s=str(g)
        for f in ('approval.e2e.ts','table-controls.e2e.ts'):
            if re.search(r"[/'\"]"+re.escape(f),s): print(name,i,(1001 if 'REAL' in name else 3001)+i,s[:200])
for f,v in ns['BROWSER_SPLIT_SPECS'].items():
    if re.search(r'(^|/)(approval|table-controls)\.e2e',f): print('split',f,v)
