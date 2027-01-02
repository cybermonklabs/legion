import json,collections,sys
out=collections.defaultdict(list);fails=collections.defaultdict(list);build=collections.defaultdict(list);n=0
for l in sys.stdin:
    try:e=json.loads(l)
    except ValueError: print('RAW',l[:300].rstrip()); continue
    p=e.get('Package','').split('envoy/')[-1];t=e.get('Test','')
    a=e['Action']
    if a=='build-output': build[e.get('ImportPath','')].append(e.get('Output',''))
    elif a=='build-fail': print('BUILD FAIL',e.get('ImportPath',''),''.join(build[e.get('ImportPath','')])[:3000])
    elif a=='output': out[p,t].append(e.get('Output',''))
    elif a=='fail' and t: fails[p].append(t)
    elif a=='pass' and t: out.pop((p,t),None)
    elif a in('pass','skip','fail') and not t:
        print(a.upper(),p,round(e.get('Elapsed',0)),'s')
        f=fails[p]
        leaf=[x for x in f if not any(y.startswith(x+'/') for y in f)]
        for x in leaf[:60]:
            n+=1
            parents=[x]
            while '/' in parents[-1]: parents.append(parents[-1].rsplit('/',1)[0])
            print('--- FAIL',p,x); print(''.join(''.join(out.get((p,y),[])) for y in parents)[-2200:])
        if a=='fail' and not f: print(''.join(out.get((p,''),[]))[-3500:])
        for k in [k for k in out if k[0]==p]: out.pop(k)
    sys.stdout.flush()
print('FAILED',n)
