# job87.py [NAMES...]: the cluster script that makes each build of out/NAME.json alone and plays its named test, then the whole package where that one passes.
import sys,json,gzip,base64,glob,os
X='/legion/scratch/tmp/t9024/plan360/endings/r87/'
names=sys.argv[1:] or [os.path.basename(p)[:-5] for p in sorted(glob.glob(X+'out/*.json'))]
L=[b for n in names for b in json.load(open(X+'out/%s.json'%n))]
assert len({b['id'] for b in L})==len(L)
blob=base64.b64encode(gzip.compress(json.dumps({'run.py':open(X+'mutrun4.py').read(),'ALL.json':json.dumps(L)}).encode())).decode()
print('''set -uo pipefail
git log --oneline -1
mkdir -p /work/tmp/mut
python3 - <<'PY'
import base64,gzip,json
for n,t in json.loads(gzip.decompress(base64.b64decode("%s"))).items(): open("/work/tmp/mut/"+n,"w").write(t)
L=json.load(open("/work/tmp/mut/ALL.json")); open("/work/tmp/mut/names","w").write("|".join(sorted({p for b in L for p in b["test"].split("|")})))
PY
export GOWORK=off; cd packages/envoy; go test -c -vet=off -o /work/tmp/base.test ./nativeclient || exit 1
cd nativeclient; /work/tmp/base.test -test.v -test.run "$(cat /work/tmp/mut/names)" > /work/tmp/base.txt 2>&1; echo "BASE exit=$? pass=$(grep -c '^--- PASS' /work/tmp/base.txt) fail=$(grep -c '^--- FAIL' /work/tmp/base.txt)"; cd ../../..
JOBS=12 python3 /work/tmp/mut/run.py "$PWD" /work/tmp/all.jsonl /work/tmp/mut/ALL.json > /work/tmp/all.txt 2>&1; echo "SET exit=$?"
sed 's/^/MUT /' /work/tmp/all.jsonl | cut -c1-1500
python3 - <<'PY'
import json,collections
R=[json.loads(l) for l in open('/work/tmp/all.jsonl')]
print('SUM',dict(collections.Counter(r['verdict'] for r in R)),'of',len(R),'expected %d')
for r in R:
    if r['verdict']!='FOUND': print('OPEN',r['id'],r['verdict'],r.get('failed',[])[:4],r.get('detail','')[:240].replace(chr(10),' '))
PY
echo MUT_DONE'''%(blob,len(L)))
