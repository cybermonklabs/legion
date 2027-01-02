s=0
git diff --name-only --diff-filter=d 1312523ae3 -- '*.go' > /work/out/changed.txt 2>/dev/null || git ls-tree -r --name-only HEAD packages/daemon | grep '\.go$' > /work/out/changed.txt
wc -l < /work/out/changed.txt
$BZ run --noshow_progress //:gazelle > /work/out/gazelle.log 2>&1 || { s=1; tail -15 /work/out/gazelle.log; }
git status --short | head -30
git diff > /work/out/gazelle.patch
(cd packages/daemon && go test ./internal/daemon -run 'State|Fixture' -update -count=1 -timeout 15m > /work/out/fix-daemon.log 2>&1; echo "fixtures daemon $?"; go test ./internal/api -update -count=1 -timeout 15m > /work/out/fix-api.log 2>&1; echo "fixtures api $?")
grep -aE '^(ok|FAIL|panic)|^ *--- FAIL|_test.go:[0-9]+: ' /work/out/fix-daemon.log /work/out/fix-api.log | cut -c1-260 | head -30
git add -A >/dev/null 2>&1; git diff --cached --stat | tail -20; git diff --cached > /work/out/all.patch; git reset -q
cd packages/daemon
go test -vet=off -count=1 -timeout 25m -json ./internal/intake ./internal/dispatch ./internal/testrank ./internal/api > /work/out/small.json 2>/work/out/small.err; echo "small $?"
cat > /work/out/sum.py <<'P'
import json,sys
src,n=sys.argv[1],int(sys.argv[2])
out={};bad=[];pk={}
for l in open(src,errors='replace'):
    try: e=json.loads(l)
    except Exception: continue
    k=(e.get('Package') or e.get('ImportPath'),e.get('Test'))
    a=e['Action']
    if a in('output','build-output'): out.setdefault(k,[]).append(e['Output'])
    elif a in('fail','pass') :
        if e.get('Test') is None: pk[k[0]]=(a,e.get('Elapsed'))
        elif a=='fail': bad.append(k)
print(pk); print(len(bad),'failed')
for (i,t),v in out.items():
    if t is None and any('_test.go:' in x or 'undefined' in x or 'panic' in x for x in v): print(i, ''.join(v)[:5000])
with open(src+'.fails','w') as f:
    for k in bad: f.write('### %s %s\n%s\n'%(k[0],k[1],''.join(out.get(k,[]))))
for k in bad[:n]:
    print('###',k[0].split('/')[-1],k[1]); print(''.join(x for x in out.get(k,[]) if not x.startswith('=== ') and not x.startswith('{') and not x.startswith('time='))[:600])
P
python3 /work/out/sum.py /work/out/small.json 40
exit $s
