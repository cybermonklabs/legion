# ts.sh <name> : on the cluster, at try.commit: writes the tables' answers, tests, Biome, types; brings back both tables and the word comparison
set -u
c=$(cat $TMPDIR/disp/try.commit); out=$TMPDIR/disp/$1
"$LEGION_REMOTE_TEST" --ref $c --out $out.log --sh '/work/bin/rt-npm-cache bun install --frozen-lockfile >/dev/null 2>&1; D=packages/envoy/internal/dispatch/doctext/testdata/display; cd packages/proof-editor
echo "== update"; bun scripts/display-cases.ts --update | cut -c1-400 | head -40
echo "== test"; bun test --timeout 47000 tests/server-outline.test.ts tests/server-display.test.ts 2>&1 | grep -vE "^\(pass\).*\[[0-9]{1,2}\.[0-9]+ms\]" | cut -c1-300 | head -90
echo "== words"; [ -f scripts/zz-words.ts ] && bun scripts/zz-words.ts $PWD/../.. | cut -c1-500
echo "== biome"; bunx biome check --diagnostic-level=warn --max-diagnostics=none scripts/display-cases.ts src tests/server-outline.test.ts tests/server-display.test.ts 2>&1 | tail -80
echo "== types"; bun run typecheck 2>&1 | grep -v zz-words | tail -30
cd ../..; echo BEGIN64; tar cz $D | base64; echo END64' > $out.out 2>&1
echo "exit $?"
sed -n '/^== update/,/^BEGIN64/p' $out.log | cut -c1-500
python3 -I - $out.log $out.tgz <<'PY'
import sys,re,base64
t=open(sys.argv[1]).read(); b=re.search(r"^BEGIN64\n(.*?)^END64",t,re.S|re.M)
data=base64.b64decode(re.sub(r"\s","",b.group(1))); open(sys.argv[2],"wb").write(data); print(len(data),"bytes of tables")
PY
