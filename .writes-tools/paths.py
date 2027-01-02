import subprocess,json,sys,re
G,rev=sys.argv[1:3]
def git(*a): return subprocess.run(['git','--git-dir='+G,*a],capture_output=True,text=True).stdout
root='packages/contracts/schemas/dispatch-openapi-v2'
files=[f for f in git('ls-tree','-r','--name-only',rev,root).split() if f.endswith('.json')]
out=set()
for f in files:
    if '/components/' in f: continue
    t=git('show',f'{rev}:{f}')
    try: d=json.loads(t)
    except Exception: continue
    ps=d.get('paths') if isinstance(d,dict) and 'paths' in d else None
    if ps:
        for p,v in ps.items():
            for m in v:
                if m in('post','put','patch','delete'): out.add(f'{m.upper()} {p}')
            if '$ref' in v: out.add('ref '+p+' '+v['$ref'])
    elif isinstance(d,dict):
        for m in d:
            if m in('post','put','patch','delete'): out.add(f'{m.upper()} {f[len(root):]}')
for x in sorted(out):
    if re.search('comment|message|deliver|broadcast|interrupt|version',x) and not x.startswith('ref'): print(x)
