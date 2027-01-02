import re,sys,glob,os
root=sys.argv[1]
log=re.sub(r'\x1b\[[0-9;]*m','',open(glob.glob(root+'/**/test.log',recursive=True)[0],encoding='utf8',errors='replace').read())
ctx={}
for p in glob.glob(root+'/**/error-context.md',recursive=True):
    t=open(p,encoding='utf8').read(); n=re.search(r'- Name: .*?>> (.*)',t).group(1)
    snap=t.split('# Test source')[0].split('```yaml')[-1]
    ctx[n.strip()]=snap.count('Is the rollout green?')
seen=set()
for m in re.finditer(r'^  (\d+)\) \[chromium\] › \S+ › (.*?)$(.*?)(?=^  \d+\) \[chromium\]|^  \d+ failed)',log,flags=re.M|re.S):
    if m.group(1) in seen: continue
    seen.add(m.group(1)); b=m.group(3)
    first=next(l.strip() for l in b.split('\n') if 'Error:' in l)
    st=re.search(r'\+\s+"status": (\d+)',b); k='key differs' if re.search(r'[-+]\s+"key"',b) else ''
    name=m.group(2).strip(' ─')
    c=[v for n,v in ctx.items() if n.startswith(name[:150])]
    print(f"{name[:58]:58} {'ARRIVED' if 'was stored' in name else 'never  '} | {first[:62]:62} | {k} {st.group(1) if st else ''} | on page x{c[0] if c else '?'}")
