set -uo pipefail
out=/work/out
mkdir -p "$out" /work/tmp
failed=0
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
result() { local rc=$1; shift; say "$* exit $rc"; if [ "$rc" -ne 0 ]; then failed=1; fi; }
finish() {
  code=$?
  git diff --binary > "$out/candidate.patch"
  (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
  exit "$code"
}
trap finish EXIT
B=bd820770ac4475b2a67483b2efa509722a8e97ec
H=9828ae9e0bdac3e41ee31aaa328295352b876ea6
say "launch=$(git rev-parse HEAD) base=$B corrected=$H"
sha256sum /work/tmp/census-fix2-overlay.patch > "$out/overlay.sha256"
git apply --check /work/tmp/census-fix2-overlay.patch && git apply /work/tmp/census-fix2-overlay.patch || exit 1
bun install --frozen-lockfile --ignore-scripts --backend=copyfile > "$out/install.log" 2>&1 || exit 1
(cd packages/contracts && bun run gen:api) > "$out/gen-api.log" 2>&1
result "$?" "required contracts API generation"
if [ "$failed" -ne 0 ]; then exit "$failed"; fi
(cd packages/envoy && CGO_ENABLED=0 go run ./cmd/dispatch-modules write) > "$out/modules-write.log" 2>&1
result "$?" "generated Dispatch module boundaries"
if [ "$failed" -ne 0 ]; then exit "$failed"; fi
bunx tsc -p scripts/dispatch/tsconfig.json > "$out/typecheck.log" 2>&1
result "$?" "census scripts typecheck with generated API inputs"
(cd packages/envoy && CGO_ENABLED=0 go test -count=1 -run '^TestEveryDispatchPackageBelongsToOneModule$/^repository$' ./internal/dispatch/tables) > "$out/module-inventory.log" 2>&1
result "$?" "Dispatch module inventory"
if [ "$failed" -ne 0 ]; then exit "$failed"; fi
llvm=/work/tmp/legion-llvm
git fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh
bun -e 'const p="/work/tmp/fetch-llvm.sh"; const s=await Bun.file(p).text(); await Bun.write(p,s.replaceAll("/tmp/legion-llvm","/work/tmp/legion-llvm"));'
bash /work/tmp/fetch-llvm.sh > "$out/llvm.log" 2>&1 || exit 1
export CGO_ENABLED=1 CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" CGO_CXXFLAGS='-O2 -g -nostdinc++' CGO_LDFLAGS='-O2 -g -fuse-ld=lld -nostdlib++'
git fetch -q --depth 1 origin "$B" "$H" || exit 1
sha256sum scripts/dispatch/reading-change-census*.ts scripts/dispatch/__fixtures__/reading-change-census-seed.json packages/envoy/internal/dispatch/readingcensus/*_test.go bun.lock > "$out/inputs.sha256"
bun scripts/dispatch/reading-change-census.ts --seeded scripts/dispatch/__fixtures__/reading-change-census-seed.json --server "$LEGION_TEST_PG_DSN" --base "$B" --corrected "$H" --work "$TMPDIR/census-current-pair-fixed" --json > "$out/census.json" 2> "$out/census.log"
result "$?" "seeded census at unchanged reader pair"
if [ "$failed" -ne 0 ]; then exit "$failed"; fi
. .github/scripts/ci-tools.sh
mkdir -p /work/tmp/bazel-bin
ci_tools_fetch bazelisk /work/tmp/bazel-bin/bazel > "$out/bazel-install.log" 2>&1 || exit 1
ci_tools_fetch bazel /work/tmp/bazel-bin/bazel-pinned >> "$out/bazel-install.log" 2>&1 || exit 1
chmod +x /work/tmp/bazel-bin/bazel /work/tmp/bazel-bin/bazel-pinned
export USE_BAZEL_VERSION=/work/tmp/bazel-bin/bazel-pinned BAZELISK_HOME=/work/tmp/bazelisk
/work/tmp/bazel-bin/bazel --output_user_root=/work/tmp/bazel --host_jvm_args=-Xmx1536m run --jobs=2 --local_resources=cpu=2 --local_resources=memory=2048 //:gazelle > "$out/gazelle.log" 2>&1
result "$?" "bazel run gazelle"
/work/tmp/bazel-bin/bazel --output_user_root=/work/tmp/bazel --host_jvm_args=-Xmx1536m shutdown >> "$out/gazelle.log" 2>&1
result "$?" "bazel shutdown"
say "done failed=$failed"
exit "$failed"
