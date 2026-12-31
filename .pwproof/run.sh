#!/usr/bin/env bash
# Bind-check proof of #17525, run at the repository root of the tested head: bash .pwproof/run.sh
# 1. compile every daemon test package; 2. run the tree tests at the head (with the bind check);
# 3. apply .pwproof/no-bind-check.patch, run the same tests, revert.
set -u
root=$(pwd)
out=/work/out/proof
mkdir -p "$out"
say() { printf 'PWPROOF %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "root=$root head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) cpus=$(nproc)"
[ -n "${LEGION_TEST_PG_DSN:-}" ] || { say "LEGION_TEST_PG_DSN is not set: no test can run"; exit 2; }
re='^(TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo|TestAChildsTaskStartsNoWorkerInTheTreeItsIssueLeftBeforeTheBind|TestAChildsTaskStartsNothingUntilTheTreeItsIssueIsPlacedInIsRecorded|TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn)$'

start=$SECONDS
(cd packages/daemon && go test -count=1 -run '^$' ./...) >"$out/compile.log" 2>&1
rc=$?
say "compile all daemon test packages exit=$rc secs=$((SECONDS - start)) packages_ok=$(grep -c '^ok' "$out/compile.log") failed_lines=$(grep -c -E '^(FAIL|---)' "$out/compile.log")"
grep -E '^(FAIL|#|.*\.go:[0-9]+:[0-9]+:)' "$out/compile.log" | head -40
start=$SECONDS
(cd packages/daemon && go vet ./internal/daemon ./internal/store) >"$out/vet.log" 2>&1
say "vet daemon+store exit=$? secs=$((SECONDS - start))"
head -20 "$out/vet.log"

run() {
  local name=$1 log=$out/$1.log rc
  start=$SECONDS
  (cd packages/daemon && go test -count=1 -v -timeout 20m -run "$re" ./internal/daemon) >"$log" 2>&1
  rc=$?
  say "$name exit=$rc secs=$((SECONDS - start))"
  grep -E -- '^\s*--- (PASS|FAIL|SKIP)|task_launch_moved_reuse_test.go:[0-9]+:|task_launch_bind_tree_test.go:[0-9]+:|task_launch_placed_tree_test.go:[0-9]+:|^(ok|FAIL|panic)' "$log" | cut -c1-700
}

run head-with-bind-check
patch=$root/.pwproof/no-bind-check.patch
file=packages/daemon/internal/store/task_custody.go
sum=$(sha256sum "$file")
if git apply "$patch"; then
  say "applied no-bind-check: $(git diff --stat | tail -1)"
  run head-without-bind-check
  git apply -R "$patch" || { say "REVERT-FAILED"; exit 3; }
  [ "$sum" = "$(sha256sum "$file")" ] || { say "the file differs after the revert"; exit 3; }
  say "reverted"
else
  say "NOT-APPLIED no-bind-check"
fi
say done
