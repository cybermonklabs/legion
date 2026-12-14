set -uo pipefail
out=/work/tmp/keys-out
mkdir -p "$out" /work/tmp
say() { printf '%s %s\n' "$(date -u +%FT%TZ)" "$*" | tee -a "$out/status.txt"; }
finish() {
  code=$?
  if [ -d /work/src/out/l3830-keys ]; then cp -a /work/src/out/l3830-keys "$out/l3830-keys"; fi
  (cd "$out" && find . -type f ! -name SHA256SUMS -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > SHA256SUMS)
  exit "$code"
}
trap finish EXIT
repo=/work/src
say "head=$(git -C "$repo" rev-parse HEAD)"
bundle=/work/tmp/keys-bundle
mkdir -p "$bundle"
sha256sum "$RT_INPUTS/keys.tar.gz" > "$out/bundle.sha256"
tar -xzf "$RT_INPUTS/keys.tar.gz" -C "$bundle" || exit 1
(cd "$bundle" && find . -type f -print0 | LC_ALL=C sort -z | xargs -0 sha256sum) > "$out/bundle-files.sha256"

refusals=0
refuse() {
  local label=$1; shift
  bash "$bundle/run.sh" "$@" > "$out/refusal-$label.log" 2>&1
  local rc=$?
  say "refusal $label exit $rc"
  if [ "$rc" -ne 64 ]; then refusals=1; fi
}
refuse wrong-mode "$repo" wrong
refuse no-mode "$repo"
refuse extra-args "$repo" candidate one two
refuse empty-grep "$repo" candidate ''
if [ -e "$repo/out/l3830-keys" ]; then
  say "a refusal created $repo/out/l3830-keys"
  refusals=1
fi
if [ "$refusals" -ne 0 ]; then exit 3; fi

llvm=/work/tmp/legion-llvm
git -C "$repo" fetch -q --depth 1 origin legion/LINUX-3830.switch-probe || exit 1
git -C "$repo" show FETCH_HEAD:packages/proof-editor/tests/zz-fetch-llvm.sh > /work/tmp/fetch-llvm.sh || exit 1
sed -i 's#/tmp/legion-llvm#/work/tmp/legion-llvm#g' /work/tmp/fetch-llvm.sh
(cd "$repo" && bash /work/tmp/fetch-llvm.sh) > "$out/llvm.log" 2>&1 || exit 1
say "llvm ready"

CC="$llvm/bin/clang" CXX="$llvm/bin/clang++" \
  bash "$bundle/run.sh" "$repo" candidate 'after-code textarea comment: K-tab-code: Tab$' > "$out/smoke.log" 2>&1
rc=$?
say "candidate filtered smoke exit $rc"
exit "$rc"
