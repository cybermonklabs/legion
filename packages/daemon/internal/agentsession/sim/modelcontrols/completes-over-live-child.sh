#!/usr/bin/env bash
# Regenerates ../testdata/n7-controls/completesOverLiveChild.itf.json, the trace that shows the
# coverage check (uncoveredAtCompletion) failing on a stop that completes while a child is live.
# It lives outside controls/, whose patches are code mutations each with its go_control_test.
#
# Usage: completes-over-live-child.sh <quint> <jq> <biome> <model-commit> <out.itf.json>
# Run it from the repository root of a clone that holds <model-commit>, so <biome> formats the trace
# with that root's biome.json, as the tree's Biome check reads it.
#
# The trace comes only from committed sources:
#   1. tests/models/agentsession at <model-commit>, whose run completesOverLiveChildRefusedTest
#      passes on the clean model: it ends with tryComplete refused while c1 is still live.
#   2. That commit's own faults/complete-without-evidence.patch, which drops the evidence conjunct
#      from the completion guard.
#   3. completes-over-live-child.patch beside this script, which replaces the run's refused
#      tryComplete with tryComplete then completeStop.
# Under both, the stop completes with c1 live, and quint must pass the run; this script refuses to
# write a trace otherwise.
set -euo pipefail

quint=$1
jq=$2
biome=$3
commit=$4
out=$5
[[ ! -d $out ]] || { printf 'completes-over-live-child: %s is a directory\n' "$out" >&2; exit 1; }
here=$(cd "$(dirname "$0")" && pwd)

work=$(mktemp -d)
stage=
trap 'rm -rf "$work"; [[ -z $stage ]] || rm -f -- "$stage"' EXIT

git archive "$commit" tests/models/agentsession | tar -x -C "$work"
(cd "$work" && patch -p1 --batch --forward --fuzz=0 <tests/models/agentsession/faults/complete-without-evidence.patch)
(cd "$work" && patch -p1 --batch --forward --fuzz=0 <"$here/completes-over-live-child.patch")
(cd "$work/tests/models/agentsession" && NO_COLOR=1 "$quint" test agentsession.qnt --main=agentsession \
  --match '^completesOverLiveChildRefusedTest$' --out-itf="$work/{test}_{seq}.itf.json" --backend=rust --verbosity=2)

trace=$(ls "$work"/completesOverLiveChildRefusedTest_*.itf.json)
"$jq" -c '.states |= map(select(has("log")) | . + {"mbt::actionTaken": "scripted", "mbt::nondetPicks": {}})' "$trace" |
  "$biome" format --stdin-file-path="$out" >"$work/out.itf.json"
states=$("$jq" -e '.states|length' "$work/out.itf.json")
stage=$(mktemp -- "$(dirname -- "$out")/.completes-over-live-child.XXXXXXXX")
if [[ -e $out ]]; then
  chmod --reference="$out" -- "$stage"
else
  chmod -- "$(printf '%o' "$((0666 & ~$(umask)))")" "$stage"
fi
cp -- "$work/out.itf.json" "$stage"
mv -f -- "$stage" "$out"
stage=
printf 'completes-over-live-child: %s at %s -> %s (%s states)\n' completesOverLiveChildRefusedTest "$commit" "$out" "$states"
