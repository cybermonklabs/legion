cd packages/daemon
go test -vet=off -gcflags=-e -count=1 -timeout 25m -json ./internal/admit ./internal/projection ./internal/intake ./internal/dispatch ./internal/testrank ./internal/api > /work/out/small.json 2>/work/out/small.err; echo "small $?"
python3 - <<'P'
import json
out={};bad=[];pk={}
for l in open('/work/out/small.json',errors='replace'):
    try: e=json.loads(l)
    except Exception: continue
    k=(e.get('Package'),e.get('Test'))
    if e['Action'] in('output','build-output'): out.setdefault(k if e['Action']=='output' else (e.get('ImportPath'),None),[]).append(e['Output'])
    elif e['Action'] in('fail','pass') :
        if e.get('Test') is None: pk[e['Package']]=(e['Action'],e.get('Elapsed'))
        elif e['Action']=='fail': bad.append(k)
print(pk); print(len(bad),'failed')
for (i,t),v in out.items():
    if t is None and any('_test.go:' in x or 'undefined' in x for x in v): print(i, ''.join(v)[:6000])
with open('/work/out/fails.txt','w') as f:
    for k in bad: f.write('### %s %s\n%s\n'%(k[0],k[1],''.join(out.get(k,[]))))
for k in bad[:60]:
    print('###',k[0].split('/')[-1],k[1]); print(''.join(x for x in out.get(k,[]) if not x.startswith('=== ') and not x.startswith('{'))[:700])
P
