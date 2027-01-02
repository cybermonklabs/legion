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
  series) PROOF_LASTS=3 PROOF_ROUND=$1 node changes.ts $base $envoy $out/$tag.json 300 stream,family,agent,sixty,last ;;
  lasts) PROOF_LASTS=2 node changes.ts $base $envoy $out/$tag.json 10 stream,last ;;
  trial) PROOF_LASTS=3 PROOF_ROUND=$1 node changes.ts $base $envoy $out/$tag.json 20 stream,family,agent,sixty,last ;;
  list20) PROOF_LIST=/priorities/verify?size=9007199254740991 PROOF_KINDS=title node changes.ts $base $envoy $out/$tag.json 20 stream ;;
  long) node changes.ts $base $envoy $out/$tag.json 300 stream ;;
  leave|between) python3 -I provoke.py changes.ts $3 provoked.ts && node provoked.ts $base $envoy $out/$tag.json 60 stream ;;
  old-leave|old-between) python3 -I provoke.py changes-old.ts ${3#old-} provoked.ts && node provoked.ts $base $envoy $out/$tag.json 60 stream ;;
  rest) node changes.ts $base $envoy $out/$tag.json 120 family,priority,agent,sixty,last ;;
  agent) node agent.ts $base $envoy $out/$tag.json 12 ;;
  single) node single.ts $base $out/$tag.json ;;
  full) node picker.ts $base $envoy $out/$tag.json full ;;
  races) node races.ts $base "$(printf '%s' "$LEGION_TEST_PG_DSN" | sed -E "s#/[^/?]*(\?|\$)#/proof_$2\1#")" $out/$tag.json both ;;
  picker) node picker.ts $base $envoy $out/$tag.json ${4:-times} ;;
esac > $out/$tag.log 2>&1
echo "exit $?"; case $3 in full|races) cut -c1-400 $out/$tag.log | tail -90 ;; *) tail -2 $out/$tag.log | cut -c1-600 ;; esac
for f in $out/$tag.json $out/$tag.log; do [ -s $f ] && [ -n "${RT_STORE:-}" ] && { $RT_STORE put $f $(basename $f) || echo "not stored: $f"; }; done
bash stack.sh down
