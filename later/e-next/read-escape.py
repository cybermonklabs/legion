import json,glob,sys,re
for r in sys.argv[1:]:
    for d in sorted(glob.glob(f'run-{r}/tester-*')):
        print('==',r,d.split('tester-')[1])
        for f in glob.glob(d+'/evidence/*/**/escape-meets-a-card.jsonl',recursive=True):
            for l in open(f):
                o=json.loads(l); e=o['escape']; c=o['clear']
                print(f"{o['storage']:4} {o['from']:8} rows {o['rowsAtTheEnd']} {[x['handOver'] for x in o['rowsSaid']]} | cut {o['busyTurnCutAfterMs']} | escape answered {e['answeredAfterMs']} {e['refused'] or ''} | clear {c and (c['afterMs'],c['answeredAfterMs'],c['refused'])} rows then {o['rowsAtTheClear']} | requests {[(x['afterMs'],x['last'][-60:].strip()) for x in o['requests']]}")
        for f in glob.glob(d+'/evidence/*/verdicts.jsonl'):
            for l in open(f):
                v=json.loads(l); t=str(v.get('reason') or '')
                print('verdict',v.get('verdict'),re.findall(r'((?:file|sql), an?-[a-z]+: [^{]{3,120}?): \{',t) or t[:300])
