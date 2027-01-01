import json,sys,glob,os
for run in sys.argv[1:]:
    print('==',run)
    for d in sorted(glob.glob(f'run-{run}/tester-role-resume-*')):
        x=glob.glob(d+'/evidence/*/codex/handled/loaded-role-resume')
        if not x: continue
        x=x[0]
        steps=[json.loads(l) for l in open(x+'/fork-topics.jsonl')]
        b=next(e for e in steps if e['step']=='before-native-resume')
        a=next(e for e in steps if e['step']=='native-resume-before-registration')
        A=a['thread']; S=b['sessionRecord']['session_id']; t0=b['at']
        ps=sorted((p for p in glob.glob(x+'/*/plugin-state.json') if 'native-resume-registered' in p),key=os.path.getmtime)
        st=min((json.load(open(p)) for p in ps),key=lambda s:s['at'])
        f=lambda th:[int(n.split('/')[-1].split('-')[0])-t0 for n in st['files'] if n.startswith(f'codex-inbox/{th}/following/')]
        v=json.load(open(x+'/verdict.json'))['verdict']
        rec=[r for r in json.dumps(st).split('"') if 'started_at' in r][:0]
        print(d.split('-')[-1],v,'| older thread taken over (ms after the look before the return)',[q for q in f(S) if q>-500],'| A taken',[q for q in f(A) if q>-500],'| look after the prompt',a['at']-t0)
