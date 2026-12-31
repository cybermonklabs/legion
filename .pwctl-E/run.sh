#!/usr/bin/env bash
# Rule A (part two of #18515): vet+build, green, red pass and negative controls, run at the repository root of the
# tested head: bash .pwctl-E/run.sh. Each pass applies its patch, runs the named tests, and restores the head.
set -u
root=$(pwd)
here=$root/.pwctl-E
out=$(mktemp -d "${TMPDIR:-/tmp}/pwctlE.XXXXXX") || { printf 'PWE no scratch directory\n'; exit 2; }
say() { printf 'PWE %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

sup=./internal/supervise
dmn=./internal/daemon
supnew='TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch|TestAnEndDecidedOnTheRunTheClaimHoldsEndsIt'
dmnnew='TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree|TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops|TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning|TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds|TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree|TestEverySenderOfAnEndNamesTheRunItWasDecidedOn'

# The daemon's existing tests that send or meet the changed ends, closes and releases, read from their files.
dmnfiles=$(cd packages/daemon/internal/daemon && { git grep -l -e 'releaseOutsideForTeam' -e '"tree_close"' -e '"end_session"' -e '"step_stop"' -e 'stopInLeftTree' -e 'stopElsewhere' -e '"pause_stop"' -e 'prepareClaimForStep' -- '*_test.go'; ls pause_*_test.go project_release*_test.go task_launch_*_test.go task_retry_launch_test.go task_outside*_test.go carried_child_*_test.go outbox_tree_cleanup_test.go 2>/dev/null; } | grep -v -e '_live_test.go$' -e '^outbox_end_run_test.go$' -e '^end_senders_scan_test.go$' | sort -u)
dmnold=$(cd packages/daemon/internal/daemon && grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' $dmnfiles | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|')
say "existing daemon tests: $(printf '%s' "$dmnold" | tr '|' '\n' | grep -c .) from $(printf '%s\n' $dmnfiles | grep -c .) files"

report() {
	local name=$1 log=$2 rc=$3 all=${4:-}
	local ran failed
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log") top-level-failed=$failed"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -30 "$log" | sed "s#^#PWE $name | #"
	fi
	if [ -n "$all" ]; then
		grep -E -- '--- (FAIL|PASS): ' "$log" | sed "s#^#PWE $name | #"
	else
		grep -E -- '--- FAIL: ' "$log" | sed "s#^#PWE $name | #"
	fi
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -80 | sed "s#^#PWE $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#PWE $name | #"
}

tests() {
	local name=$1 pkg=$2 re=$3 log=$out/$1-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -count=1 -v -timeout 30m -run "^($re)\$" >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $? ${4:-}
}

restore() { git checkout -q -- packages/daemon && git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }; }

control() {
	local name=$1 pkg=$2 re=$3
	if ! git apply "$here/patches/$name.patch"; then
		say "RESULT $name: the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	tests "$name" "$pkg" "$re" all
	restore
}

vetbuild() {
	local name=$1 log=$out/$1-vetbuild.log rc
	(cd packages/daemon && go build ./... && go vet ./...) >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	head -60 "$log" | sed "s#^#PWE vetbuild/$name | #"
}

vetbuild head
(cd packages/daemon && go test $sup -count=1 -timeout 30m -v >"$out/whole-supervise.log" 2>&1)
report whole/supervise "$out/whole-supervise.log" $?
tests head $sup "$supnew" all
tests head $dmn "$dmnnew" all
tests head-existing $dmn "$dmnold"

# Red pass: every end's run is current again (endOutdated refuses nothing), as before ends named their run.
control red $sup "$supnew"
control red $dmn "$dmnnew"

control C-no-tree-check $dmn 'TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
control C-no-generation-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control C-no-precut-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control C-no-inlock-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control C-no-inlock-check $dmn 'TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree|TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
control C-unnamed-is-base $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control C-no-carry $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch'
control C-moved-in-not-business-removed $dmn 'TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree'
control C-refusal-dropped $dmn 'TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops'
control C-scan $dmn 'TestEverySenderOfAnEndNamesTheRunItWasDecidedOn'
control C-pause-named $dmn 'TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning'
control C-treeclose-unnamed $dmn 'TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
control C-release-first $dmn 'TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
control C-no-left-standing $dmn 'TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree'
say "done"
