# n26/c-slow.sh: after the labels, #23354 and its control
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; C=$(cat n26/head)
W=//packages/envoy/internal/dispatch/store
one() { # one <name> <commit> <labels...>: one launch of the slow test's part, with the test's times and refusals
  n=$1; c=$2; shift 2; a=(); for l in "$@"; do a+=(--bazel "$l"); done
  "$LEGION_REMOTE_TEST" --ref "$c" "${a[@]}" --cpus 16 --cpu-request 14 --mem 48Gi --work-disk 96Gi --out "slow/$n.txt" --tail 60 --title "INFRA-10507 stamps test, $n" > "slow/$n.log" 2>&1; echo "slow $n exit $? $(date -u +%H:%M)"
  grep -aE '^//.*(PASSED|FAILED)|^Executed|cap ' "slow/$n.txt" | sort -u | cut -c1-220; tr -d '\026\017\016' < "slow/$n.txt" | grep -aE '(FAIL|PASS): +TestTheReleaseBefore|row_security_materialize_test.go:' | cut -c1-240 | head -14
  grep -ahoE '2027[0-9]{4}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "slow/$n.txt" "slow/$n.log" | sort -u | head -2
}
for i in $(seq 2000); do [ -f n26/labels.done ] && break; sleep 5; done; [ -f n26/labels.done ] || { echo "n26/labels.done never came"; exit 1; }
one head "$(cat slow/head)" $(cat slow/labels)
one ctl "$(cat slow/ctl)" $W:store_test_shard_$(cat slow/shard)
