# both.sh <name> : one run on the cluster at try.commit: the editor's answers, then Go's, both tests, today's Go lists, the word comparison, Biome and types
set -u
cd $TMPDIR/disp
cp wic.ts edit/packages/proof-editor/scripts/zz-words.ts; cp new/zz_outline_scratch_test.go edit/packages/envoy/internal/dispatch/pmdoc/
bash try.sh > try.out 2>&1; rm edit/packages/proof-editor/scripts/zz-words.ts edit/packages/envoy/internal/dispatch/pmdoc/zz_outline_scratch_test.go
grep -oE '^[0-9a-f]{40}$' try.out | tail -1 > try.commit; c=$(cat try.commit); [ ${#c} = 40 ] || { cat try.out; exit 1; }
out=$TMPDIR/disp/$1; echo "tests $c"
"$LEGION_REMOTE_TEST" --ref $c --out $out.log --sh 'R=$PWD; /work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1; D=packages/envoy/internal/dispatch/doctext/testdata/display
cd packages/proof-editor
echo "== update"; bun scripts/display-cases.ts --update | cut -c1-300 | head -40
echo "== test"; bun test --timeout 47000 tests/server-outline.test.ts tests/server-display.test.ts tests/engine-bundle.test.ts tests/server-text.test.ts 2>&1 | grep -vE "^\(pass\).*\[[0-9]{1,2}\.[0-9]+ms\]" | cut -c1-300 | head -90
echo "== words"; [ -f scripts/zz-words.ts ] && bun scripts/zz-words.ts $R | cut -c1-500
echo "== biome"; bunx biome check --diagnostic-level=warn --max-diagnostics=none scripts/display-cases.ts src tests/server-outline.test.ts tests/server-display.test.ts tests/engine-bundle.test.ts 2>&1 | grep -vE "warning|^ *$" | tail -60
echo "== types"; bun run typecheck 2>&1 | grep -v zz-words | tail -30
cd $R/packages/envoy
echo "== go"; cp $R/$D/trees.json /work/tmp/editor-trees.json; go test -tags testhooks ./internal/dispatch/doctext -run "^TestTheGoCopyDrawsEachDisplayCase$" 2>&1 | tail -40 | cut -c1-700; go vet -tags testhooks ./internal/dispatch/doctext
go test -tags testhooks ./internal/dispatch/doctext -run "^TestTheGoCopyDrawsEachDisplayCase$" -update 2>&1 | tail -3; mv $R/$D/trees.json /work/tmp/go-trees.json; cp /work/tmp/editor-trees.json $R/$D/trees.json
SCRATCH_OUT=/work/tmp/lists.json go test -tags testhooks ./internal/dispatch/pmdoc -run "^TestScratchOutlines$" 2>&1 | tail -3
cp $R/$D/places.json /work/tmp/places.json; echo "== end"; cd /work/tmp; echo BEGIN64; tar cz editor-trees.json go-trees.json places.json lists.json 2>/dev/null | base64; echo END64' > $out.out 2>&1
echo "exit $?"
sed -n '/^== update/,/^== end/p' $out.log | cut -c1-500
mkdir -p $out.d; python3 -I - $out.log $out.d/all.tgz <<'PY'
import sys,re,base64
t=open(sys.argv[1]).read(); b=re.search(r"^BEGIN64\n(.*?)^END64",t,re.S|re.M)
data=base64.b64decode(re.sub(r"\s","",b.group(1))); open(sys.argv[2],"wb").write(data); print(len(data),"bytes of tables")
PY
tar xzf $out.d/all.tgz -C $out.d && ls $out.d
