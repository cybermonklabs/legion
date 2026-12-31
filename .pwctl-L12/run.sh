#!/usr/bin/env bash
# Rule B (a move ends a task worker only once its launch is settled) and the seen-locator bind: vet+build, green,
# red and negative controls at the tested head (the bind commit), run at the repository root: bash .pwctl-L12/run.sh
# Each pass puts its code in place with a patch, runs the named tests, and restores the head.
set -u
root=$(pwd)
here=$root/.pwctl-L12
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlL12.XXXXXX") || { printf 'L12 no scratch directory\n'; exit 2; }
say() { printf 'L12 %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

dmn=./internal/daemon
api=./internal/api
st=./internal/store

# names PATTERN...: the top-level test functions of the files the patterns match under packages/daemon/internal,
# as one -run alternation. The patterns are expanded there, so pass them quoted.
names() {
	(
		cd packages/daemon/internal || exit 1
		shopt -s nullglob
		local files=()
		for p in "$@"; do
			files+=($p)
		done
		[ ${#files[@]} -gt 0 ] || exit 0
		grep -hoE '^func Test[A-Za-z0-9_]+\(' "${files[@]}" | sed -e 's/^func //' -e 's/($//' | sort -u | paste -sd'|' -
	)
}
count() { if [ -z "$1" ]; then echo 0; else printf '%s\n' "$1" | tr '|' '\n' | wc -l; fi; }

new='TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo|TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker'
launch=$(names 'daemon/task_launch*_test.go')
moves=$(names 'daemon/carried_child_*_test.go' daemon/handover_outbox_move_test.go daemon/left_tree_step_stop_test.go \
	daemon/outbox_start_left_test.go daemon/boot_start_left_test.go 'daemon/stop_moved_*_test.go' daemon/native_listing_stop_after_move_test.go \
	'daemon/project_move*_test.go' daemon/every_claim_walk_test.go daemon/outbox_deployment_role_test.go daemon/design_news_carried_test.go \
	daemon/design_news_agents_moves_test.go daemon/sub_architect_catch_up_moved_test.go daemon/task_claim_left_release_test.go)
apis=$(names api/claim_start_answers_test.go 'api/claim_retry*_test.go' 'api/task_retry*_test.go' api/launch_failure_retry_test.go)
custody=$(names store/task_custody_test.go)
say "sets: launch=$(count "$launch") moves=$(count "$moves") api=$(count "$apis") custody=$(count "$custody") (top-level test functions)"
for set in launch moves apis custody; do
	[ -n "${!set}" ] || say "UNKNOWN set $set: no test function found"
done

report() {
	local name=$1 log=$2 rc=$3 all=${4:-}
	local ran failed
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log") top-level-failed=$failed"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -40 "$log" | sed "s#^#L12 $name | #"
	fi
	if [ -n "$all" ]; then
		grep -E -- '--- (FAIL|PASS): ' "$log" | sed "s#^#L12 $name | #"
	else
		grep -E -- '--- FAIL: ' "$log" | sed "s#^#L12 $name | #"
	fi
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | grep -vE 'pass [0-9]+ answered' | head -60 | sed "s#^#L12 $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#L12 $name | #"
}

# tests NAME PKG RE [all]: run the top-level tests matching RE in PKG.
tests() {
	local name=$1 pkg=$2 re=$3 all=${4:-} log=$out/$1-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 30m -run "^($re)\$" >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $? "$all"
}

restore() { git checkout -q -- packages/daemon && git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }; }

put() {
	if ! git apply "$here/patches/$1.patch"; then
		say "RESULT $1: the patch did not apply"
		return 1
	fi
	say "applied $1: $(git diff --stat -- packages/daemon | tail -1)"
}

vetbuild() {
	local name=$1 log=$out/$1-vetbuild.log rc
	(cd packages/daemon && go build ./... && go vet ./...) >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	head -60 "$log" | sed "s#^#L12 vetbuild/$name | #"
}

# The head: the bind commit on rule B's commit.
vetbuild head
tests head-new $dmn "$new" all
tests head-launch $dmn "$launch"
tests head-moves $dmn "$moves"
tests head-api $api "$apis"
tests head-custody $st "$custody"

# The red pass: the base's code (part two's head, before these two commits) under the head's tests. Each new
# test and row must fail here.
if put to-base; then
	tests red-base $dmn "$new" all
	restore
fi

# Rule B's commit alone: the bind's code removed (the bind's control). Row "another end" must fail; the others pass.
if put to-commit1; then
	vetbuild commit1
	tests commit1-new $dmn "$new" all
	tests commit1-launch $dmn "$launch"
	restore
fi

# Controls of rule B at the head: the gate that never refuses fails the move's-end row; no search fails the
# unfinished-launch test.
for c in ctl-gate-off ctl-no-search; do
	if put $c; then
		tests $c $dmn "$new" all
		restore
	fi
done
say "done"
