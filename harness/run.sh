#!/usr/bin/env bash
# run.sh <root of the base>: runs the tests that both changes touch in this tree, then the tests in doubt in this tree and in the base.
set -uo pipefail
top=$PWD; base=$1; worst=0
side() {
  local name=$1 root=$2 re=$3 out; shift 3; out=$(mktemp)
  cd "$root/packages/daemon"; go test "$@" -run "$re" -count 1 -v -timeout 40m >"$out" 2>&1; local status=$?; cd "$top"
  grep -av ' INFO \| WARN \| ERROR ' "$out" | grep -a '^ *--- \(FAIL\|SKIP\)\|_test\.go:[0-9]*:\|^FAIL\|^ok\|^panic' | cut -c1-700
  echo "SIDE_END $name exit=$status top-pass=$(grep -ac '^--- PASS' "$out") top-fail=$(grep -ac '^--- FAIL' "$out") skip=$(grep -ac '^--- SKIP' "$out")"
}
(cd packages/daemon && go vet ./internal/record/... ./internal/workflow/... ./internal/admit/ ./internal/store/... ./internal/daemon/ && go vet -tags e2e ./internal/record/... ./internal/workflow/... ./internal/admit/ ./internal/store/... ./internal/daemon/ && test -z "$(gofmt -l internal)") && echo "SIDE_END vets pass" || echo "SIDE_END vets FAIL"
side both "$PWD" "$(cat harness/tests.re)" ./internal/record ./internal/workflow ./internal/admit ./internal/store ./internal/daemon
side doubt-change "$PWD" "$(cat harness/doubt.re)" ./internal/daemon
side doubt-base "$PWD/$base" "$(cat harness/doubt.re)" ./internal/daemon
exit 0
