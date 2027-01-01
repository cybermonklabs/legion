import json,sys
def walk(o,path=''):
    if isinstance(o,dict):
        if 'pid' in o and ('started' in o): yield path,o
        for k,v in o.items(): yield from walk(v,path+'.'+k)
    elif isinstance(o,list):
        for i,v in enumerate(o): yield from walk(v,f'{path}[{i}]')
for d in sys.argv[1:]:
    x=d+'/evidence/handled-loaded-role-resume/codex/handled/loaded-role-resume/'
    print('==',d); ev=[]
    for f in ('fork-topics.jsonl','role-resume.jsonl','served-by.jsonl'):
        try: ls=open(x+f)
        except OSError: continue
        for l in ls:
            e=json.loads(l); ev.append((e['at'],f[:5],e.get('step') or 'served',sorted({(p.split('.')[1].split('[')[0],o['pid'],o.get('started'),str(o.get('parent',''))) for p,o in walk(e)})))
    ev.sort(key=lambda z:z[0]); t0=ev[0][0]
    for a,f,s,v in ev[:16]: print(f'{(a-t0)/1000:7.2f}',s[:44],' '.join(f'{k}:{p}({t})' for k,p,t,q in v))
