import gzip,json,collections,re
for n in ('hooks','plain'):
    msg=collections.defaultdict(str); f=set()
    for l in gzip.open(f'res5/res/{n}.json.gz','rt'):
        if '"Action":"output"' in l:
            d=json.loads(l); 
            if d.get('Test'): msg[d['Test'].split('/')[0]]+=d['Output'] if len(msg[d['Test'].split('/')[0]])<200000 else ''
        elif '"Action":"fail"' in l:
            d=json.loads(l)
            if d.get('Test') and '/' not in d['Test']: f.add(d['Test'])
    other=[t for t in sorted(f) if 'no blocks are recorded for' not in msg[t]]
    print(n,len(f),'fail; not for a missing recording:',other)
