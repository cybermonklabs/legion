set -uo pipefail
out=/work/out
mkdir -p "$out" /work/tmp
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() {
  code=$?
  (cd "$out" && find . -maxdepth 1 -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
  exit "$code"
}
trap finish EXIT
B=bd820770ac4475b2a67483b2efa509722a8e97ec
H=9828ae9e0bdac3e41ee31aaa328295352b876ea6
say "head=$(git rev-parse HEAD) base=$B corrected=$H"
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
bun -e 'const p="/work/tmp/fetch-llvm.sh"; const s=await Bun.file(p).text(); await Bun.write(p,s.replaceAll("/tmp/legion-llvm","/work/tmp/legion-llvm"));'
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
git fetch -q --depth 1 origin "$B" "$H" || exit 1
bun install --frozen-lockfile --ignore-scripts > "$out/install.log" 2>&1 || exit 1
sha256sum scripts/dispatch/reading-change-census*.ts scripts/dispatch/__fixtures__/reading-change-census-seed.json packages/envoy/internal/dispatch/readingcensus/*_test.go bun.lock > "$out/inputs.sha256"
bun scripts/dispatch/reading-change-census.ts --seeded scripts/dispatch/__fixtures__/reading-change-census-seed.json \
  --server "$LEGION_TEST_PG_DSN" --base "$B" --corrected "$H" --work "$TMPDIR/census-current-pair" --json > "$out/census.json" 2> "$out/census.log"
rc=$?
say "seeded current-pair census exit $rc"
if [ "$rc" -eq 0 ]; then
  python3 - "$out/census.json" <<'PY'
import json, sys
r=json.load(open(sys.argv[1]))
print(json.dumps({k:r.get(k) for k in ['route','complete','readerChanges','liveWriterShape','unknown']},sort_keys=True))
PY
fi
exit "$rc"
