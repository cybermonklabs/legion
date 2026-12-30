import json,sys,pathlib,collections,datetime
F=pathlib.Path('/legion/scratch/tmp/tester/cfinal/run-52800081070')
def iso(ms): return datetime.datetime.fromtimestamp(ms/1000,datetime.timezone.utc).strftime('%H:%M:%S.%f')[:-3]
for job in sys.argv[1:]:
    d=next((F/f'tester-{job}').rglob('listener-change.jsonl')); print('=====',job)
    for l in open(d):
        r=json.loads(l); s=json.dumps({k:v for k,v in r.items() if k!='at'})
        print(iso(r['at']) if 'at' in r else '-', s[:420] if 'quiet' in s or 'step' in r else s[:160])
        if sum(1 for _ in s)>10**7: break
    q=d.parent/'quiet'/'final-journal.jsonl'
    print('--- quiet journal')
    for l in open(q):
        if 'may be missing' in l or 'may have' in l or 'expired' in l or 'restored' in l: print(l[:900])
