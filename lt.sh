set -u; mkdir -p /work/evidence; W=$(mktemp -d); cd packages/envoy; D=internal/dispatch
names() { grep -hoE '^func Test\w+' "$@" | sed 's/func //' | sort -u | paste -sd'|'; }
echo "LT gofmt [$(gofmt -l internal cmd | head -n 5)]"
( go vet ./... > /work/evidence/vet.log 2>&1; echo "LT vet all RC=$?"; grep -E '\.go:[0-9]+:[0-9]+' /work/evidence/vet.log | head -n 12 | sed 's/^/LT > /' ) & v=$!
go test -c -o $W/api.test ./$D/api > /work/evidence/api.build 2>&1; echo "LT api build RC=$?"
go test -c -o $W/refs.test ./$D/refs > /work/evidence/refs.build 2>&1; echo "LT refs build RC=$?"
one() { n=$1; d=$2; b=$3; re=$4; (cd $d && $W/$b.test -test.v -test.timeout 25m -test.run "$re") > /work/evidence/$n.log 2>&1; rc=$?; echo "LT $n RC=$rc pass=$(grep -acE '^--- PASS' /work/evidence/$n.log) fail=$(grep -acE '^--- FAIL' /work/evidence/$n.log) skip=$(grep -acE '^--- SKIP' /work/evidence/$n.log)"; grep -aE '^ *--- FAIL' /work/evidence/$n.log | head -n 20 | sed 's/^/LT /'; [ $rc = 0 ] || grep -aE '_test.go:[0-9]+: ' /work/evidence/$n.log | grep -v storetest: | head -n 12 | cut -c1-330 | sed 's/^/LT > /'; }
A=$D/api
one census $A api "^($(names $A/issue_key_census_test.go $A/issue_key_window_test.go $A/transaction_rule_test.go))\$"
one reference $A api "^($(names $A/references_*test.go $A/reference_*test.go $A/item_blocks_test.go $A/artifact_items_test.go))\$"
one guard $A api "^($(names $A/ownerless_comment_*_test.go $A/message_replay_release1_test.go $A/release1_*_test.go $A/post_delete_later_release_test.go))\$"
one refs $D/refs refs .
wait $v
(cd ../../scripts/search-measure && python3 -m unittest dispatch_read_test) > /work/evidence/measure.log 2>&1; echo "LT dispatch_read_test RC=$? $(grep -E "^Ran|^OK|^FAILED" /work/evidence/measure.log | tr "\n" " ")"
echo "LT end"
