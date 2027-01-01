import json,sys,glob,re
d=sys.argv[1]
for f in sorted(glob.glob(d+'/**/*',recursive=True)):
    try: t=open(f,errors='replace').read()
    except Exception: continue
    if '"cardTurnAfterMs"' not in t: continue
    print('FILE',f[len(d):],len(t))
    dec=json.JSONDecoder(); seen=set()
    for m in re.finditer(r'\{"storage":"(file|sql)","from":',t):
        try: o,_=dec.raw_decode(t[m.start():])
        except Exception as e: print('bad',str(e)[:60]); continue
        k=(o['storage'],o['from'])
        if k in seen: continue
        seen.add(k); print(k,sorted(o)); print(' first',json.dumps(o.get('first'))[:420]); print(' second',json.dumps(o.get('second'))[:420]); print(' rows',o.get('rowsAtTheEnd'))
