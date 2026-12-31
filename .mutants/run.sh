#!/usr/bin/env bash
# Planted-fault run for INFRA-10310 PR 1 round 4 (not for merge). Baseline, then each patch in
# .mutants: apply, run the package's tests on PostgreSQL, revert. A fault is caught when its run
# has a failing test; a build failure is reported as such, never as caught.
set -u
pkg=packages/daemon/cmd/migration-rollback-check
echo "HEAD $(git rev-parse HEAD)"
go version
echo "LEGION_TEST_PG_DSN set: ${LEGION_TEST_PG_DSN:+yes}"
if [ -z "${LEGION_TEST_PG_DSN:-}" ]; then
	echo "UNKNOWN: LEGION_TEST_PG_DSN is unset, so the PostgreSQL tests cannot run"
	exit 2
fi
logs=$(mktemp -d)
summary() { # name log code
	local name=$1 log=$2 code=$3 failed passed verdict
	failed=$(grep -c -- '--- FAIL' "$log")
	passed=$(grep -c -- '--- PASS' "$log")
	if grep -qE '\[build failed\]|\[setup failed\]|^# github.com' "$log"; then
		verdict=BUILD-FAILED
		grep -E '^\S+\.go:[0-9]+:[0-9]+: ' "$log" | head -5
	elif [ "$failed" -gt 0 ]; then
		verdict=CAUGHT
	elif [ "$code" -eq 0 ] && [ "$passed" -gt 0 ]; then
		verdict=GREEN
	else
		verdict=UNKNOWN
	fi
	grep -E -- '^\s*--- FAIL: ' "$log" | sed -E 's/^\s*--- FAIL: (\S+).*/FAILED '"$name"' \1/'
	echo "RESULT $name $verdict exit=$code passed=$passed failed=$failed"
}
unit() { # name
	(cd packages/daemon && go test -count=1 -v ./cmd/migration-rollback-check) >"$logs/$1.log" 2>&1
	summary "$1" "$logs/$1.log" $?
}
echo "=== baseline"
unit baseline
grep -E '^(ok|FAIL)\s' "$logs/baseline.log"
for p in .mutants/*.patch; do
	name=$(basename "$p" .patch)
	echo "=== $name"
	if ! git apply "$p"; then
		echo "RESULT $name APPLY-FAILED"
		continue
	fi
	git diff --stat | tail -1
	unit "$name"
	git apply -R "$p" || {
		echo "REVERT-FAILED $name"
		exit 3
	}
done
echo "=== final tree"
grep -h '^RESULT ' "$logs"/*.log 2>/dev/null
echo "=== done"
