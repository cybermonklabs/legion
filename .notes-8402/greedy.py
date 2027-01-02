import re,sys
log,script=sys.argv[1:3]
inputs=re.search(r'var greedyInputs = \[\]string\{(.*?)\}\n',open(script).read()).group(1)
inputs=re.findall(r'"((?:[^"\\]|\\.)*)"',inputs)
sec=''; n=0; rows={}
for l in open(log,errors='replace'):
    if l.startswith('== '): sec=l.strip(); n=0; continue
    if sec.startswith('== greedy'):
        if re.match(r'GREEDY \w+ \d+ \d+ exit',l): print('ENDED',sec,l.strip()[:120])
        m=re.search(r'\| MB most (\d+) all (\d+)',l)
        if m:
            k=n%56; n+=1; t=re.search(r'took (\S+) (.*?) \| MB',l)
            rows.setdefault(sec,[]).append((int(m.group(1)),int(m.group(2)),'write' if k<28 else 'read',inputs[k%28],(t.group(1)+' '+t.group(2)[:110]) if t else ''))
for s,x in rows.items():
    print(s,len(x),'of 56')
    for op in ('write','read'):
        y=sorted((r for r in x if r[2]==op),reverse=True)[:8]
        for r in y: print('  ',op,repr(r[3]).ljust(18),'most',r[0],'all',r[1],r[4])
