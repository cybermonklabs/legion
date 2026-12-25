#!/usr/bin/env bash
# Scratch only, never merged: run //:jj_pin_attestation_test with <rev>'s harness and with this
# tree's, each with a hook spliced in before its summary that prints the sha256 of every archive it
# built, and compare the two lists. The script under test is this tree's in both runs.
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
flags=(--config=ci --nocache_test_results --spawn_strategy=worker,processwrapper-sandbox,local)
test_log=$(bazel info "${flags[@]}" bazel-testlogs)/jj_pin_attestation_test/test.log || exit 3
out=$(mktemp -d)
cp -p "$harness" "$out/head.sh"
git show "$rev:$harness" > "$out/old.sh" || exit 3
status=0
for which in old head; do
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
bazel shutdown > /dev/null 2>&1
if [ -s "$out/old.sums" ] && cmp -s "$out/old.sums" "$out/head.sums"; then
  echo "sums: the two lists are identical"
else
  echo "sums: the two lists differ:"
  diff "$out/old.sums" "$out/head.sums"
  status=1
fi
exit "$status"
