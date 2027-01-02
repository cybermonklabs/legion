#!/usr/bin/env bash
# run.sh <round> <before|after> <changes|rest|agent|single|picker>: one case on one build
set -uo pipefail
P=/work/tmp/p; cd $P; out=$P/out; mkdir -p $out; tag=$3-$2-$1
bash stack.sh up "$2" || exit 1
base=http://127.0.0.1:$(sed -nE "s/^export DISPATCH_E2E_PORT=['\"]?([0-9]+).*/\1/p" current.env); envoy=$(sed -nE "s/^export FAKE_ENVOY_PORT=['\"]?([0-9]+).*/\1/p" current.env)
echo "== $tag $(date -u +%T)"
case $3 in
  changes) node changes.ts $base $envoy $out/$tag.json 120 stream ;;
  list) PROOF_LIST=/priorities/verify?size=9007199254740991 PROOF_KINDS=title node changes.ts $base $envoy $out/$tag.json 90 stream ;;
  long) node changes.ts $base $envoy $out/$tag.json 300 stream ;;
  rest) node changes.ts $base $envoy $out/$tag.json 120 family,priority,agent,sixty,last ;;
  agent) node agent.ts $base $envoy $out/$tag.json 12 ;;
  single) node single.ts $base $out/$tag.json ;;
  picker) node picker.ts $base $envoy $out/$tag.json ${4:-times} ;;
esac > $out/$tag.log 2>&1
echo "exit $?"; tail -2 $out/$tag.log | cut -c1-600
bash stack.sh down
