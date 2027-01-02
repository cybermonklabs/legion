# TESTS: packages to test, one line each, with an optional -run pattern after a tab
bash .impl9/step_build_quick.sh || true
cd packages/envoy
go test -c -o /dev/null ./internal/dispatch/model >/dev/null 2>&1
echo "== tests $(date -u +%H:%M:%S)"
go test -tags testhooks -p 3 -timeout 40m -json $(grep -v '^#' ../../.impl9/tests.txt) > /work/tmp/tests.json 2> /work/tmp/tests.err
python3 - <<'PY'
import json,collections
fail=[];out=collections.defaultdict(list);pk=[]
for l in open('/work/tmp/tests.json',errors='replace'):
    try:e=json.loads(l)
    except ValueError: print('RAW',l[:300].rstrip()); continue
    k=(e.get('Package','').split('internal/')[-1],e.get('Test',''))
    if e['Action'] in('output','build-output'): out[k if e['Action']=='output' else (e.get('ImportPath',''),'')].append(e.get('Output',''))
    elif e['Action']=='fail':
        (fail if k[1] else pk).append(k)
    elif e['Action'] in('pass','skip') and not k[1]: print(e['Action'].upper(),k[0],round(e.get('Elapsed',0)))
leaf=[f for f in fail if not any(g!=f and g[0]==f[0] and g[1].startswith(f[1]+'/') for g in fail)]
for f in leaf:
    print('--- FAIL',*f); print(''.join(out[f])[-2500:])
for p in pk:
    print('PACKAGE FAIL',p[0]); 
    if not any(f[0]==p[0] for f in fail): print(''.join(out[p])[-3000:])
for k,v in out.items():
    if k[1]=='' and '[' in k[0]: print('BUILD',k[0],''.join(v)[:1500])
print('FAILED',len(leaf),'tests in',len(pk),'packages')
PY
tail -5 /work/tmp/tests.err
