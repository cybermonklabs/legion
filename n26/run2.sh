# n26/run.sh: at the join: after the control of n24, the generators, types, lints, vets and client tests; if clean, the labels
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; C=$(cat n26/head)
W=//packages/envoy/internal/dispatch/store
one() { # one <name> <commit> <labels...>: one launch of the slow test's part, with the test's times and refusals
  n=$1; c=$2; shift 2; a=(); for l in "$@"; do a+=(--bazel "$l"); done
  "$LEGION_REMOTE_TEST" --ref "$c" "${a[@]}" --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi --out "slow/$n.txt" --tail 60 --title "INFRA-10507 stamps test, $n" > "slow/$n.log" 2>&1; echo "slow $n exit $? $(date -u +%H:%M)"
  grep -aE '^//.*(PASSED|FAILED)|^Executed|cap ' "slow/$n.txt" | sort -u | cut -c1-220; tr -d '\026\017\016' < "slow/$n.txt" | grep -aE '(FAIL|PASS): +TestTheReleaseBefore|row_security_materialize_test.go:' | cut -c1-240 | head -14
  grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "slow/$n.txt" "slow/$n.log" | sort -u | head -2
}
for i in $(seq 500); do grep -q ' exit ' x24.sum 2>/dev/null && break; sleep 5; done
"$LEGION_REMOTE_TEST" --ref "$C" --sh "$(cat n26/gen.sh)" --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi --out n26/gen.txt --tail 80 --title "INFRA-10507 join: generators" > n26/gen.log 2>&1; echo "generators exit $? $(date -u +%H:%M)"
grep -aE '^[a-z0-9-]+ exit [0-9]+$' n26/gen.txt | tr '\n' ';'; echo; sed -n '/^generated files that differ/,/^#####/p' n26/gen.txt | head -30
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n26/gen.txt n26/gen.log | sort -u | head -2
one head "$(cat slow/head)" $(cat slow/labels)
if ! grep -q '^##### done' n26/gen.txt || grep -aE '^[a-z0-9-]+ exit [1-9]' n26/gen.txt || [ "$(sed -n '/^generated files that differ/,/^#####/p' n26/gen.txt | grep -c '|')" != 0 ]; then echo "not clean: the labels do not run"; one ctl "$(cat slow/ctl)" $W:store_test_shard_$(cat slow/shard); exit 1; fi
A=(); while read -r l; do A+=(--bazel "$l"); done < n26/labels
"$LEGION_REMOTE_TEST" --ref "$C" "${A[@]}" --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 14400 --out n26/out.txt --tail 60 --title "INFRA-10507 join with the train's group" > n26/run.log 2>&1
echo "labels exit $? $(date -u +%H:%M)"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|TIMEOUT|no such target|^LEGION_REMOTE_TEST_EXIT' n26/out.txt | grep -avE ' PASSED in ' | sort -u | cut -c1-220
grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' n26/out.txt n26/run.log | sort -u | head -3
one ctl "$(cat slow/ctl)" $W:store_test_shard_$(cat slow/shard)
