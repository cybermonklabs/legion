import json,sys,glob,re
for run in sys.argv[1:]:
    for d in sorted(glob.glob(f'run-{run}/tester-*')):
        v=[json.load(open(p)) for p in glob.glob(d+'/**/verdict.json',recursive=True)]
        for x in v:
            r=x.get('reason') or ''
            m=re.search(r'"held":\s*(\[.*?\])',r)
            print(d.split('/')[1],x['name'],x['verdict'],r[:170].replace('\n',' '),'| held',(m.group(1)[:600] if m else ''))
        for p in glob.glob(d+'/**/role-resume.jsonl',recursive=True):
            t0=None
            for l in open(p):
                e=json.loads(l); t0=t0 or e['at']
                if not e['step'].startswith(('next-server','left-registered','role-after','evidence')): continue
                s=e.get('standing') or e; sh=lambda z:str(z)[9:13]
                print('   %6.2f %-38s'%((e['at']-t0)/1000,e['step']),'source',sh(e.get('source') or s.get('source')),'left',sh(e.get('left') or s.get('left')),'| record',sh((s.get('session') or {}).get('session_id')),'| files',[k[9:13] for k in (s.get('rolesSaved') or {})],'| reg',{k:(z.get('status'),str(z.get('by'))[:6]) for k,z in (s.get('registrations') or {}).items()},'| owner',(s.get('owner') or {}).get('seq'),(s.get('owner') or {}).get('pid'),'| servers',[(q['pid'],q['state']) for q in s.get('servers') or []],{k:e[k] for k in('shownIn','holderAfterAnotherPrompt','shownInAtTheEnd','error') if k in e})
