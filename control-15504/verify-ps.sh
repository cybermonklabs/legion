#!/usr/bin/env bash
# The checks of INFRA-8839's ps callers change, the PR stacked on #10471, run at its head (the
# working directory): vet, gofmt, the shells, the push step's tests, and the new test failing with
# the fix taken out. Not part of the PR.
set -uo pipefail
repo=$PWD
step() { printf '\n== %s\n' "$*"; }
new='^TestPushStepEndsTheSessionWherePsNamesAProcessTwice$'

cd "$repo/packages/daemon" || exit 1
step "daemon go vet, and with -tags e2e"
go vet ./internal/leakguard && go vet -tags e2e ./internal/daemon && echo "VET: ok"
step "gofmt"
gofmt -l internal/leakguard internal/daemon | grep -v '/testdata/'; echo "gofmt listed the files above (none: clean)"
step "the new test, the fix taken out (the work's sid read through ps again)"
reverted=$(mktemp)
awk -v old='ps -o sid= -p $$ | tr -d '"' '"' >"$PREPUSH_DIR/sid"' 'index($0, ">\"$PREPUSH_DIR/sid\"") && !/^#/ { print old; next } { print }' \
  docker/githooks/prepush-work >"$reverted" && cat "$reverted" >docker/githooks/prepush-work
git diff -- docker/githooks/prepush-work | grep -E '^[-+][^-+]'
go test -count=1 ./internal/leakguard -run "$new" -v 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)|left after it ended|^\s+[0-9]+ ' | head -40
echo "exit ${PIPESTATUS[0]}"
git checkout -- docker/githooks/prepush-work
step "the new test at the head"
go test -count=1 ./internal/leakguard -run "$new" -v 2>&1 | grep -E '^\s*--- |^(ok|FAIL|panic)'
echo "exit ${PIPESTATUS[0]}"
step "every test of leakguard, at the head"
go test -count=1 -timeout 90m ./internal/leakguard 2>&1 | grep -E '^\s*--- FAIL|^(ok|FAIL|panic)'
echo "exit ${PIPESTATUS[0]}"
step "the hook's push-step tests of cmd/legion, at the head"
go test -count=1 -timeout 30m ./cmd/legion -run 'TestTheLeakCheckHandsTheScriptItsLinesAndRef|TestASignal|TestAPushStep|TestThePrePush|TestThePushSteps' -v 2>&1 | grep -E '^--- |^(ok|FAIL|panic)'
echo "exit ${PIPESTATUS[0]}"

cd "$repo" || exit 1
step "shell"
sh -n packages/daemon/docker/githooks/prepush-work && bash -n .github/scripts/ci-leg.sh packages/envoy/deploy/scripts/autodeploy_test_env.sh && echo "sh -n, bash -n: ok"
if command -v shellcheck >/dev/null; then
  shellcheck packages/daemon/docker/githooks/prepush-work .github/scripts/ci-leg.sh packages/envoy/deploy/scripts/autodeploy_test_env.sh 2>&1 | tail -20
  echo "shellcheck exit ${PIPESTATUS[0]}"
fi
step "ci-leg's test"
bash .github/scripts/ci-leg.test.sh 2>&1 | grep -E 'FAIL|^not ok|passed|failed' | tail -8
echo "exit ${PIPESTATUS[0]}"
step "done"
