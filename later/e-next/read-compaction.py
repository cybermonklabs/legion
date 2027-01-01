import json,sys,glob
for run in sys.argv[1:]:
    for p in sorted(glob.glob(f'run-{run}/**/compaction-meets-a-message.jsonl',recursive=True)):
        print('==',run,p.split('/')[1])
        for l in open(p):
            e=json.loads(l)
            print('-',json.dumps({k:v for k,v in e.items() if k not in('words',)},separators=(',',':'))[:1700])
