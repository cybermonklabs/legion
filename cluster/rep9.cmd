python3 - <<'P'
p='packages/daemon/internal/daemon/rank_order.go'; t=open(p).read()
a='\twork, err := w.dispatch.ProjectWork(reading, w.dispatchProject)\n'
assert a in t
t=t.replace(a,'\twork, err, missing := probedOrder(reading, w)\n\tif missing {\n\t\tcancel()\n\t\treturn true, nil\n\t}\n')
t+="""
func probedOrder(ctx context.Context, w *workflowRuntime) (work issues.ProjectWork, err error, missing bool) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Fprintf(os.Stderr, "NO-ORDER %T\\n", w.dispatch)
			missing = true
		}
	}()
	work, err = w.dispatch.ProjectWork(ctx, w.dispatchProject)
	return work, err, false
}
"""
t=t.replace('\t"time"\n','\t"os"\n\t"time"\n',1).replace('\t"github.com/sjawhar/envoy/clock"\n','\t"github.com/sjawhar/envoy/clock"\n\t"github.com/sjawhar/envoy/dispatchwire/issues"\n',1)
open(p,'w').write(t)
P
cd packages/daemon
gofmt -l internal/daemon
go test ./internal/daemon -vet=off -count=1 -timeout 50m -json > /work/out/daemon.json 2>/work/out/daemon.err; echo "daemon $?"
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
python3 /work/out/sum.py /work/out/daemon.json 60
grep -aoh 'NO-ORDER [*A-Za-z.]*' /work/out/daemon.json /work/out/daemon.err | sort | uniq -c
T=TestABlockerThatFinishesWakesTheWorkerThatIsNotStopped
go test ./internal/daemon -vet=off -count=12 -timeout 30m -run "^$T\$" -v >/work/out/blocker.log 2>&1; grep -aE '^--- |^ok|^FAIL|gave up' /work/out/blocker.log | cut -c1-200
git checkout -q .
