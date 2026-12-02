set +e
cd packages/daemon || exit 2
fails=0
run() { local id=$1 to=$2 pat=$3; shift 3
  echo "=== LIST $id $*"; local listed; listed=$(go test -list "$pat" "$@" 2>&1); echo "$listed" | grep -v -E "^(ok|\?) " 
  echo "=== RUN $id -timeout $to $* -run $pat"
  go test -v -count=1 -timeout "$to" "$@" -run "$pat" 2>&1 | grep -E -- "^(=== RUN|--- (PASS|FAIL|SKIP)|PASS$|FAIL|ok |panic:)|_test\.go:[0-9]+:"
  local rc=${PIPESTATUS[0]}; echo "=== EXIT $id $rc"; ((rc == 0)) || fails=$((fails + 1)); }
run c-merge-no-close 30m '^(TestAnIssueClosesWhenTheChecksOfItsGoalPass|TestAWriteToItsOwnIssueIsTakenWhileTheIssueWaits)$' ./internal/daemon
run c-close-on-checks 30m '^TestAnIssueClosesWhenTheChecksOfItsGoalPass$' ./internal/daemon
run c-before-merge-next-head 30m '^TestANextChangeNeedsAPassAtItsOwnHead$' ./internal/daemon
run c-no-checks 30m '^TestAnIssueClosesWhenTheChecksOfItsGoalPass$' ./internal/daemon
run c-children-read 30m '^TestAChildFiledAfterTheBootHoldsItsRootsClose$' ./internal/daemon
run c-fail-opens-change 30m '^TestAnIssueClosesWhenTheChecksOfItsGoalPass$' ./internal/daemon
run c-wait-visible 30m '^TestAnIssueClosesWhenTheChecksOfItsGoalPass$' ./internal/daemon
echo "=== CHECKS-DONE fails=$fails"
exit $((fails > 0))
