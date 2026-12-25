#!/usr/bin/env bash
# The tester's run of INFRA-7388's checks in a remote test pod, at the repository root of a commit
# that is the head under test plus this directory. RT_SECOND_ROOT holds the pull request's base,
# whose envoy-dispatch and listener the comparing tests take as the base's build.
# usage: run.sh positive
#        run.sh controls <id>...
# Each control is .tester-ctl/ctl/<id>.patch with its .json (test; optional run, package, tags,
# budget); the pod applies it, runs that test alone, records the outcome and the log, and
# reverts it.
set -u
root=$(pwd)
out=/work/tester-evidence
mkdir -p "$out" /work/tmp/base
[ -n "${LEGION_TEST_PG_DSN:-}" ] || { echo "NO-POSTGRES: LEGION_TEST_PG_DSN is empty, so the pod started no database"; exit 70; }
export DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" BROKER_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN"
export LEGION_GO_JOB_ARTIFACTS="$out"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts > "$out/bun-install.log" 2>&1 || { echo "BUN-INSTALL-FAILED"; exit 70; }
( cd "$RT_SECOND_ROOT/packages/envoy" && go build -o /work/tmp/base/dispatch ./cmd/dispatch && go build -o /work/tmp/base/listener ./cmd/listener ) > "$out/base-build.log" 2>&1 || { echo "BASE-BUILD-FAILED"; tail -20 "$out/base-build.log"; exit 70; }
export RESULTS_RULES_BASE_DISPATCH_BIN=/work/tmp/base/dispatch RESULTS_RULES_BASE_LISTENER_BIN=/work/tmp/base/listener
echo "base built from $RT_SECOND_ROOT"

e2e='^(TestResultsRulesRefuseAPassWithNoNegativeControl|TestResultsRulesRefuseAPassWithNoNegativeControlInEventMode|TestResultsRulesCountOnlyTheCIAppsRun|TestResultsRulesCountOnlyTheCIAppsRunInEventMode|TestResultsRulesResolveARenamedJobThroughTheMap|TestResultsRulesResolveARenamedJobThroughTheMapInEventMode|TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackTo|TestResultsRulesResolveThroughTheMapOfTheCommitTheBranchMovesBackToInEventMode|TestResultsRulesImportTheMap|TestResultsRulesImportTheMapInEventMode|TestResultsRulesCostNoRequestAndOneStatement|TestResultsRulesCostNoRequestAndOneStatementInEventMode|TestResultsRulesReadTwoRunsOfOneNameAsAmbiguous|TestResultsRulesReadTwoRunsOfOneNameAsAmbiguousInEventMode|TestResultsRulesRecordEachWorkflowRunAttempt|TestResultsRulesRecordEachWorkflowRunAttemptInEventMode|TestResultsRulesNameEachChecksRepository|TestResultsRulesNameEachChecksRepositoryInEventMode)$'

case "${1:-}" in
positive)
  cd "$root/packages/envoy"
  start=$(date +%s)
  go test -p 1 -parallel 2 -tags e2e -count=1 -timeout 150m -v -run "$e2e" ./cmd/dispatch/ > "$out/e2e.log" 2>&1
  echo "E2E EXIT $? SECS $(( $(date +%s) - start ))"
  start=$(date +%s)
  go test -count=1 -timeout 30m -v -run '^TestMergeBotResultsReadsRuntime$' ./cmd/dispatch/ > "$out/gate.log" 2>&1
  echo "GATE EXIT $? SECS $(( $(date +%s) - start ))"
  grep -hE '^(--- |ok|FAIL)' "$out/e2e.log" "$out/gate.log"
  ;;
controls)
  shift
  for id in "$@"; do
    spec="$root/.tester-ctl/ctl/$id.json"
    read -r test run budget package tags < <(python3 -c '
import json, sys
j = json.load(open(sys.argv[1]))
t = j["test"]
default = "" if t.startswith("TestMergeBotResultsReadsRuntime") or j.get("package") else "e2e"
print(t, j.get("run") or "^" + t + "$", j.get("budget", "15m"), j.get("package", "./cmd/dispatch/"), j.get("tags", default) or "-")
' "$spec")
    [[ $tags == - ]] && tags=""
    if ! git -C "$root" apply -p1 "$root/.tester-ctl/ctl/$id.patch" > "$out/$id.apply" 2>&1; then
      echo -e "CONTROL\t$id\tAPPLY-FAILED"
      continue
    fi
    start=$(date +%s)
    ( cd "$root/packages/envoy" && go test ${tags:+-tags "$tags"} -p 1 -count=1 -timeout "$budget" -v -run "$run" "$package" ) > "$out/$id.log" 2>&1
    code=$?
    secs=$(( $(date +%s) - start ))
    if grep -qE '^ok\s' "$out/$id.log"; then verdict=TEST-PASSED
    elif grep -qE '\[build failed\]|^# github.com|\[setup failed\]' "$out/$id.log"; then verdict=BUILD-FAILED
    elif grep -qE '^(--- FAIL|FAIL\s|panic: test timed out)' "$out/$id.log"; then verdict=TEST-FAILED
    else verdict="OTHER(exit=$code)"; fi
    echo -e "CONTROL\t$id\t$verdict\t${secs}s\t$test"
    git -C "$root" apply -R -p1 "$root/.tester-ctl/ctl/$id.patch" > /dev/null 2>&1 || { echo "REVERT-FAILED $id"; exit 70; }
  done
  ;;
tests)
  # run.sh tests <package> <run-regex> [tags]: the rows themselves, with no control applied
  cd "$root/packages/envoy"
  log="$out/tests-$(echo "$2" | tr -c 'a-z0-9' '_').log"
  start=$(date +%s)
  go test ${4:+-tags "$4"} -p 1 -count=1 -timeout 20m -v -run "$3" "$2" > "$log" 2>&1
  code=$?
  echo -e "TESTS\t$2\texit=$code\t$(( $(date +%s) - start ))s\tpass=$(grep -cE -- '--- PASS' "$log")\tskip=$(grep -cE -- '--- SKIP' "$log")\tfail=$(grep -cE -- '--- FAIL' "$log")"
  grep -E -- '--- (PASS|SKIP|FAIL)' "$log"
  ;;
*) echo "usage: run.sh positive | controls <id>..."; exit 64 ;;
esac
