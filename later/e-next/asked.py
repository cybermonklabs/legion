import json,sys
for f in sys.argv[1:]:
    print('==',f.split('/')[3] if 'tester-' in f else f); right=wrong=0; bad=[]; ended={}
    for l in open(f):
        r=json.loads(l)
        for k,v in r.items():
            if k.startswith('posts-'):
                for p in v:
                    want=1 if p.get('isExpected') is True else 0 if p.get('isExpected') is False else None
                    if want is None: bad.append(('open',k,p)); continue
                    if p['rows']==want: right+=1
                    else: wrong+=1; bad.append((k,p))
            if k=='endedAfterMs': ended=v
    print('right',right,'wrong',wrong,'endedAfterMs',ended); print(bad[:6])
