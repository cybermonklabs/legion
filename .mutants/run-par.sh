#!/usr/bin/env bash
# Planted-fault run for INFRA-10310 PR 1 round 4c (not for merge), with WORKERS workers in parallel.
# The baseline runs first and must be GREEN, else the run stops and lists the failing tests. Each
# worker has its own git worktree of HEAD and takes every WORKERS-th patch of .mutants: apply, run
# the package's tests on PostgreSQL, revert. A fault is caught when its run has a failing test, or
# its tests panic, crash or time out; a build failure is reported as such, never as caught.
set -u
workers=${WORKERS:-6}
root=$(pwd)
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
	elif grep -qE '^(panic: |fatal error: )' "$log"; then
		verdict=CAUGHT # the tests did not finish: a scan that never ends, or that crashes, fails them
		grep -m1 -E '^(panic: |fatal error: )' "$log"
	elif [ "$code" -eq 0 ] && [ "$passed" -gt 0 ]; then
		verdict=GREEN
	else
		verdict=UNKNOWN
	fi
	grep -E -- '^\s*--- FAIL: ' "$log" | sed -E 's/^\s*--- FAIL: (\S+).*/FAILED '"$name"' \1/'
	echo "RESULT $name $verdict exit=$code passed=$passed failed=$failed"
}
unit() { # dir name
	local start=$SECONDS
	(cd "$1/packages/daemon" && go test -count=1 -v -timeout 6m -skip TestSurvey ./cmd/migration-rollback-check) >"$logs/$2.log" 2>&1
	summary "$2" "$logs/$2.log" $?
	echo "TIME $2 $((SECONDS - start))s"
}
echo "=== baseline"
unit "$root" baseline | tee "$logs/baseline.out"
grep -E '^(ok|FAIL)\s' "$logs/baseline.log"
if ! grep -q '^RESULT baseline GREEN ' "$logs/baseline.out"; then
	echo "=== the baseline is not GREEN; no fault ran"
	grep -E -- '^\s*--- FAIL|_test\.go:[0-9]+:|^panic|^fatal error' "$logs/baseline.log" | head -100
	exit 1
fi
patches=(.mutants/*.patch)
echo "=== ${#patches[@]} faults on $workers workers"
for ((i = 0; i < workers; i++)); do
	(
		dir=$(mktemp -d)/w$i
		if ! git worktree add -q --detach "$dir" HEAD; then
			echo "UNKNOWN: worker $i has no worktree"
			exit 1
		fi
		for ((n = i; n < ${#patches[@]}; n += workers)); do
			p=${patches[$n]}
			name=$(basename "$p" .patch)
			if ! git -C "$dir" apply "$root/$p"; then
				echo "RESULT $name APPLY-FAILED"
				continue
			fi
			unit "$dir" "$name"
			if ! git -C "$dir" apply -R "$root/$p"; then
				echo "REVERT-FAILED $name"
				exit 3
			fi
		done
		echo "WORKER $i done"
	) >"$logs/worker$i.out" 2>&1 &
done
wait
for ((i = 0; i < workers; i++)); do
	echo "=== worker $i"
	grep -vE '^RESULT ' "$logs/worker$i.out"
done
echo "=== results"
grep -h '^RESULT ' "$logs"/worker*.out | sort
echo "=== counts"
grep -h '^RESULT ' "$logs"/worker*.out | awk '{print $3}' | sort | uniq -c
echo "faults: ${#patches[@]}, results: $(grep -h '^RESULT ' "$logs"/worker*.out | wc -l)"
echo "=== done"
