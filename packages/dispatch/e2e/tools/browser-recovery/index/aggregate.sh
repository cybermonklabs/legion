#!/usr/bin/env bash
set -euo pipefail
inputs=$1
base=fc9b21dcf2acd42716bd8536388eea41b1db8a09
out=/work/mainwatch
scratch=$(mktemp -d "$RUNNER_TEMP/observed.XXXXXXXX")
mkdir -p "$out" "$scratch/bin" "$scratch/conf"
exec > >(tee "$out/observation.txt") 2>&1
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$scratch/bin/bazel"
ci_tools_fetch bazel-diff "$scratch/bin/bazel-diff"
chmod 755 "$scratch/bin/bazel" "$scratch/bin/bazel-diff"
export PATH="$scratch/bin:$PATH"
test "$(git rev-parse HEAD)" = "$base"
HOME="$scratch/conf" TESTED_SHA="$base" bash .github/actions/setup-bazel/home-rc.sh
query='kind("^test_suite rule$", filter("^//packages/dispatch:e2e_", //packages/dispatch:all))'
bz() { bazel --bazelrc="$scratch/conf/.bazelrc" --host_jvm_args=-Xmx16g query --config=ci --output=label "$@"; }
makehash() {
 local name=$1; shift
 bazel-diff generate-hashes --workspacePath "$PWD" --bazelPath "$scratch/bin/bazel" --bazelStartupOptions=--batch --bazelStartupOptions="--bazelrc=$scratch/conf/.bazelrc" --bazelStartupOptions=--host_jvm_args=-Xmx16g --bazelStartupOptions="--output_base=$scratch/$name-output" --bazelCommandOptions=--config=ci --partialGraph "$@" "$scratch/$name.json"
}
impact() {
 local label=$1 old=$2 new=$3
 bazel-diff get-impacted-targets --startingHashes "$scratch/$old.json" --finalHashes "$scratch/$new.json" --targetType Rule --output "$out/$label.patterns"
 test -s "$out/$label.patterns"
 printf 'tests(set(%s)) intersect (attr(tags, "[\\[ ]browser[,\\]]", tests(//packages/dispatch:all)) union attr(args, "dispatch-browser-built-inputs[.]sh", tests(//packages/dispatch:all)))\n' "$(paste -sd ' ' "$out/$label.patterns")" >"$scratch/test.query"
 bz --query_file="$scratch/test.query" >"$out/$label.labels"
 echo "$label: $(wc -l <"$out/$label.patterns") affected rules, $(wc -l <"$out/$label.labels") browser labels"
}
for mode in main current probe; do
 opts=()
 if [[ $mode == current ]]; then
   git apply "$inputs/candidate.patch"
   git add -- packages/dispatch/BUILD.bazel packages/dispatch/e2e/README.md packages/dispatch/e2e/population.bzl packages/dispatch/e2e/spec-targets.test.ts
   test "$(git write-tree)" = f10e16c19f47cd4f7563848714a6333ffdcaab28
 fi
 if [[ $mode == probe ]]; then opts=(--excludeTargetsQuery "$query"); fi
 echo "$mode baseline $(git write-tree)"
 bz "$query" >"$out/$mode.suites"
 test -s "$out/$mode.suites"
 makehash "$mode" "${opts[@]}"
 for spec in signin.multiprocess inbox-threads push-device; do
   file=packages/dispatch/e2e/$spec.e2e.ts
   cp "$file" "$scratch/original"
   if [[ $spec = push-device ]]; then git apply "$inputs/pr14484-reverse.patch"; else printf '\n// controlled test input edit\n' >>"$file"; fi
   makehash "$mode-$spec" "${opts[@]}" --baseHashes "$scratch/$mode.json" --partialGraphRebuildPattern go.mod,go.sum,go.work.sum
   if [[ $spec = push-device ]]; then impact "$mode-$spec" "$mode-$spec" "$mode"; else impact "$mode-$spec" "$mode" "$mode-$spec"; fi
   cp "$scratch/original" "$file"
   git diff --exit-code -- "$file"
 done
done
bz 'tests(//packages/dispatch:e2e_all)' >"$out/full.labels"
python3 - "$out" "$inputs" <<'PY'
import pathlib,json,sys
out,inputs=map(pathlib.Path,sys.argv[1:]);read=lambda name:set((out/name).read_text().splitlines()); index=json.loads((inputs/'population.json').read_text()); labels={t['label'] for t in index['targets']}; assert labels and labels==read('full.labels');print('complete declared group',len(labels))
for spec in ['signin.multiprocess','inbox-threads','push-device']:
  expected={t['label'] for t in index['targets'] if 'e2e/'+spec+'.e2e.ts' in t['specs']};before=read('current-'+spec+'.patterns');after=read('probe-'+spec+'.patterns');kept=read('probe-'+spec+'.labels'); removed=before-after
  print(spec,'direct',sorted(expected),'removed',sorted(removed),'not suites',sorted(removed-read('current.suites')),'additional',sorted(after-before),'probe',sorted(kept)); assert expected and expected<=before and expected<=after
  assert removed and removed<=read('current.suites') and not after-before and kept==expected
  missing=next(iter(expected));assert expected-(kept-{missing})=={missing}; print('omission control detected',missing)
PY
