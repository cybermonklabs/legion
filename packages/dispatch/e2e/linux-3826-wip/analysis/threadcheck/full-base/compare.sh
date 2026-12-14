#!/usr/bin/env bash
# Usage: compare.sh <base-results> <candidate-results> <two-build-results> <out-dir>
base=$1 candidate=$2 twobuild=$3 out=$4
mkdir -p "$out"
cd /legion/scratch/tmp/parity-clone/packages/dispatch || exit 3
cmp=e2e/acceptance/inbox-thread-parity-compare.ts
run() {
  local name=$1; shift
  timeout 170 bun "$cmp" "$@" >"$out/$name.out" 2>&1
  local s=$?
  printf '%s exit %s | %s\n' "$name" "$s" "$(grep -v '^CONTROL DATA' "$out/$name.out" | head -c 300 | tr '\n' ' ')"
}
run base-self "$base" "$base" --base
run main "$base" "$candidate" --correction=selected-agent-current --selected-proof="$twobuild"
run expected "$base" "$base" --expected-candidate "$out/expected.json"
for c in drop-descendant drop-answer other-branch reader-excerpt own-refresh missing-action forbidden-action mount-read wrong-read-set; do
  run "control-$c" "$base" "$out/expected.json" "--control=$c" "$out/$c.json"
done
for c in selected-blank selected-stale selected-withdrawn selected-deleted selected-access selected-not-found selected-unavailable selected-reader selected-other-conversation selected-cross-reader proof-oracle proof-extra-page proof-larger-limit proof-unrelated-read proof-stale-selected proof-stale-list proof-slower-refresh proof-slower-withdrawal proof-slower-rename proof-slower-add proof-slower-edit proof-slower-delete proof-missing-reply-pair proof-retired-missing-content proof-retired-stale-content proof-retired-slower-update proof-retired-actions proof-retired-empty-control; do
  run "control-$c" "$base" "$candidate" --correction=selected-agent-current --selected-proof="$twobuild" "--control=$c" "$out/$c.json"
done
