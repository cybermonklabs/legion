#!/usr/bin/env bash
# Scratch only, never merged: run //:jj_pin_attestation_test with <rev>'s harness and with this
# tree's, each with a hook spliced in before its summary that prints the sha256 of every archive it
# built, and compare the two lists: the archives both build must be byte-identical.
# usage: scratch-10266-onebuild-sums.sh <rev>
set -uo pipefail
rev=${1:?usage: scratch-10266-onebuild-sums.sh <rev>}

# shellcheck source=.github/scripts/ci-tools.sh
. .github/scripts/ci-tools.sh
bin=$(mktemp -d)
ci_tools_fetch bazel "$bin/bazel" || exit 3
chmod 755 "$bin/bazel"
export PATH=$bin:$PATH

harness=.github/scripts/jj-pin-attestation.test.sh
script=.github/scripts/jj-pin-attestation.sh
flags=(--config=ci --nocache_test_results --spawn_strategy=worker,processwrapper-sandbox,local)
test_log=$(bazel info "${flags[@]}" bazel-testlogs)/jj_pin_attestation_test/test.log || exit 3
out=$(mktemp -d)
cp -p "$harness" "$out/head.sh"
cp -p "$script" "$out/head-script.sh"
git show "$rev:$harness" > "$out/old.sh" || exit 3
git show "$rev:$script" > "$out/old-script.sh" || exit 3
status=0
for which in old head; do
  cp "$out/$which-script.sh" "$script"
  python3 - "$out/$which.sh" "$harness" <<'PY' || exit 3
import sys

src, dst = sys.argv[1:]
with open(src, encoding="utf-8") as handle:
    text = handle.read()
hook = '(cd "$work/releases" && find . -name "*.tar.gz" | LC_ALL=C sort | xargs sha256sum) | sed "s/^/ARCHIVE /"\n'
if text.count('\nsummary "') != 1:
    sys.exit(f"sums: {src} holds no single summary line")
with open(dst, "w", encoding="utf-8") as handle:
    handle.write(text.replace('\nsummary "', "\n" + hook + 'summary "'))
PY
  rm -f "$test_log"
  run=0
  bazel test "${flags[@]}" //:jj_pin_attestation_test > "$out/$which.bazel" 2>&1 || run=$?
  grep -E '^//:jj_pin_attestation_test ' "$out/$which.bazel" || tail -n 30 "$out/$which.bazel"
  echo "sums: $which: bazel test exited $run; $(grep -m 1 '^Results:' "$test_log" 2>/dev/null || echo 'Results: none')"
  [ "$run" -eq 0 ] || status=1
  grep '^ARCHIVE ' "$test_log" | sed 's/^ARCHIVE //' > "$out/$which.sums"
  echo "sums: $which: $(wc -l < "$out/$which.sums") archives"
  sed "s/^/sums: $which: /" "$out/$which.sums"
done
cp -p "$out/head.sh" "$harness"
cp -p "$out/head-script.sh" "$script"
bazel shutdown > /dev/null 2>&1
python3 - "$out/old.sums" "$out/head.sums" <<'PY' || status=1
import sys


def read(path):
    with open(path, encoding="utf-8") as handle:
        return {path: digest for digest, path in (line.split(None, 1) for line in handle.read().splitlines())}


old, head = (read(path) for path in sys.argv[1:])
common = sorted(old.keys() & head.keys())
differ = [path for path in common if old[path] != head[path]]
for path in sorted(old.keys() - head.keys()):
    print(f"sums: only in the old list: {path}")
for path in sorted(head.keys() - old.keys()):
    print(f"sums: only in the head list: {path}")
for path in differ:
    print(f"sums: differs: {path}")
print(f"sums: {len(common)} archives in both lists, {len(common) - len(differ)} of them identical")
sys.exit(1 if differ or not common else 0)
PY
exit "$status"
