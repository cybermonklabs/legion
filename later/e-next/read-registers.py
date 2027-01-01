import json,glob,sys,re
for run in sys.argv[1:]:
    d=glob.glob(f'run-{run}/tester-dies-with-a-message')[0]
    print('=====',run)
    for f in glob.glob(d+'/evidence/*/verdicts.jsonl'):
        for l in open(f,errors='replace'):
            o=json.loads(l); r=str(o.get('reason',''))
            n=r.count('does not advertise steer'); print(' verdict',o.get('verdict'),'| "does not advertise":',n,'|',re.sub(r'("session [^"]*does not advertise steer",?)+','…',r)[:200],'|',r[-260:] if r else '')
    print('  files',[ (g.split('/evidence/')[1].split('/',1)[1],len(open(g,errors='replace').read())) for g in glob.glob(d+'/evidence/*/**/*.jsonl',recursive=True)][:22])
