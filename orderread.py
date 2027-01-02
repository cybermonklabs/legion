# Facts of the compaction jobs and of the silent-Dispatch jobs, from their own files and from the journal.
import json,glob,re,sys,datetime
run=sys.argv[1]
ts=lambda s: datetime.datetime.fromisoformat(s.replace('Z','+00:00')).timestamp()*1000
for b in sorted(glob.glob(f'/legion/scratch/tmp/tester/cfinal/run-{run}/tester-pi-*')):
    print('##',b.split('tester-pi-')[1])
    for f in glob.glob(b+'/**/compaction-order.jsonl',recursive=True):
        print('  ',{k:v for k,v in json.loads(open(f).read().splitlines()[-1]).items() if k!='at'})
        d=f.rsplit('/',1)[0]; J=[]
        for z in open(d+'/final-native-journal.jsonl'):
            e=json.loads(z); J.append(e)
        for o in map(json.loads,open(d+'/compaction-order-rounds.jsonl')):
            n=lambda w:w[-3:-1]
            print('  ',o['round'],'held',o['heldMs'],'ended',o['endedAfterMs'],'in the hold',o['handedInTheHold'],o['handedAs'][:5],'| late',[(n(v['words']),'after') for v in o['late']],'readLate',len(o['readLate']),'missing',len(o['missing']),'twice',len(o['twice']),'requests',o['requests'],'| rows',' '.join(n(w) for w in o['rows'])[:90])
    for f in glob.glob(b+'/**/silent-dispatch.jsonl',recursive=True):
        for k,v in json.loads(open(f).read().splitlines()[-1]).items():
            if k!='at': print('   ',k,json.dumps(v)[:420])
