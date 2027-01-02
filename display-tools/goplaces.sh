# the Go copy over the table of trees, without -update, and today's lists of each row of places
set -u
c=$(cat $TMPDIR/disp/try.commit); out=$TMPDIR/disp/$1
"$LEGION_REMOTE_TEST" --ref $c --out $out.log --sh 'cd packages/envoy && go test -tags testhooks ./internal/dispatch/doctext -run "^TestTheGoCopyDrawsEachDisplayCase$" 2>&1 | tail -40 | cut -c1-900; go vet -tags testhooks ./internal/dispatch/doctext; SCRATCH_OUT=/tmp/places.json go test -tags testhooks ./internal/dispatch/pmdoc -run "^TestScratchOutlines$" -v 2>&1 | tail -20; echo BEGIN64 && gzip -9 -c /tmp/places.json | base64 && echo END64' > $out.out 2>&1
echo "exit $?"
grep -nE '^(ok|---|FAIL|PASS)|undefined|\.go:[0-9]' $out.log | head -30 | cut -c1-400
python3 -I - $out.log $out.json <<'PY'
import sys,re,base64,gzip
t=open(sys.argv[1]).read(); b=re.search(r"^BEGIN64\n(.*?)^END64",t,re.S|re.M)
data=gzip.decompress(base64.b64decode(re.sub(r"\s","",b.group(1)))); open(sys.argv[2],"wb").write(data); print(len(data),"bytes of answers")
PY
