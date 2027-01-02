# runs the Go copy over the table on the build cluster and keeps its answers in $1
set -u
c=$(cat $TMPDIR/disp/try.commit); out=$TMPDIR/disp/$1
"$LEGION_REMOTE_TEST" --ref $c --out $out.log --sh 'cd packages/envoy && go test -tags testhooks ./internal/dispatch/doctext -run "^TestTheGoCopyDrawsEachDisplayCase$" -update -v 2>&1 | tail -30; go test -tags testhooks ./internal/dispatch/doctext -run "^TestTheGoCopyDrawsEachDisplayCase$" 2>&1 | tail -40 | cut -c1-600; go vet -tags testhooks ./internal/dispatch/doctext; cd internal/dispatch/doctext/testdata/display && echo BEGIN64 && gzip -9 -c trees.json | base64 && echo END64' > $out.out 2>&1
echo "exit $?"
grep -nE '^(ok|---|FAIL|PASS)|undefined|\.go:[0-9]' $out.log | head -30 | cut -c1-300
python3 -I - $out.log $out.json <<'PY'
import sys,re,base64,gzip
t=open(sys.argv[1]).read(); b=re.search(r"^BEGIN64\n(.*?)^END64",t,re.S|re.M)
data=gzip.decompress(base64.b64decode(re.sub(r"\s","",b.group(1)))); open(sys.argv[2],"wb").write(data); print(len(data),"bytes of answers")
PY
