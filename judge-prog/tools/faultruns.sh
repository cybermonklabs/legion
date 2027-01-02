#!/usr/bin/env bash
# faultruns.sh [NAME...]: each fault of fault-list.txt (or the named ones) against its named test, five at a time; fault-NAME.log, and a word for each in fault-results.txt
cd /legion/scratch/tmp/impl/judge-prog/faults
one() { n=$1 s=$2 p=$3 t=$4; case $p in ./cmd/cipherd/) l=//packages/envoy/cmd/cipherd:cipherd_nats_sets_test;; *) q=${p#./}; q=${q%/}; l=//packages/envoy/$q:$(basename $q)_test;; esac
  top=${t%%/*}; run="^$top\$"; [ "$top" = "$t" ] || run="$run/^${t#*/}\$"
  LEGION_REMOTE_TEST_OWN_ACCOUNT=1 "$LEGION_REMOTE_TEST" --ref $s --class build-nosandbox-spot --cpus 12 --mem 48Gi --work-disk 80Gi --test-disk 12Gi --sandbox-mem 12Gi --title "INFRA-9351: the stored fault $n" --out $PWD/fault-$n.log --bazel $l --test-arg "-test.run=$run" > fault-$n.console 2>&1; r=$?
  if grep -q -- "--- FAIL: $t " fault-$n.log; then w=FOUND; elif grep -q '\.go:[0-9]*:[0-9]*: ' fault-$n.log && ! grep -q -- '--- ' fault-$n.log; then w="DOES-NOT-COMPILE?"; else w=NOT-FOUND; fi; echo "$w exit=$r $n $t" | tee -a fault-results.txt; }
export -f one; awk -v w=" $* " 'NF>=4 && (w=="  " || index(w," "$1" "))' fault-list.txt | sort -u -k1,1 | xargs -P 6 -L 1 bash -c 'one "$@"' _
