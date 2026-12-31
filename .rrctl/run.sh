#!/usr/bin/env bash
# The reopened-root/retree/stranded-warm-pod follow-up's green pass, red pass and negative controls, run at the
# repository root of the tested head: bash .rrctl/run.sh
# Each pass puts its code in place, runs the named tests, and restores the head.
set -u
root=$(pwd)
here=$root/.rrctl
out=$(mktemp -d "${TMPDIR:-/tmp}/rrctl.XXXXXX") || { printf 'RR no scratch directory\n'; exit 2; }
say() { printf 'RR %s %s\n' "$(date -u +%H:%M:%SZ)" "$*"; }
say "out=$out head=$(git rev-parse HEAD 2>/dev/null || echo UNKNOWN) $(go version) pg=$([ -n "${LEGION_TEST_PG_DSN:-}" ] && echo set || echo UNSET)"

sb=./internal/runtime/sandbox
dmn=./internal/daemon
order2='TestATreeCleanupKeepsTheSandboxesOfARootReopenedBeforeItReadsWhereTheyBelong'
launch='TestATaskLaunchPutsItsWorkerInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere'
start='TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere'
sweep='TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled'
next='TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain'
related='Test.*(Moved|Carried|Carry|LeftTree|OldTree|Elsewhere|PlacedIn|StaleTree|TreeCleanup|TreesCleanup|Reopened|MovedBack).*|TestAStartWaitingAtTheStopIsTheMovedClaimsOneStart|TestATaskLaunchIsTheMovedClaimsOneStart'

report() {
	local name=$1 log=$2 rc=$3
	local ran failed
	ran=$(grep -cE '^=== RUN   Test[A-Za-z0-9_]+$' "$log")
	failed=$(grep -cE '^--- FAIL: Test[A-Za-z0-9_]+ ' "$log")
	say "RESULT $name exit=$rc top-level-ran=$ran top-level-passed=$(grep -cE '^--- PASS: Test[A-Za-z0-9_]+ ' "$log") top-level-failed=$failed"
	if [ "$ran" = 0 ]; then
		say "UNKNOWN $name: no test ran"
		tail -40 "$log" | sed "s#^#RR $name | #"
	fi
	grep -E -- '--- (FAIL|PASS): ' "$log" | sed "s#^#RR $name | #"
	grep -E '^\s+[a-z_]+_test\.go:[0-9]+: ' "$log" | head -80 | sed "s#^#RR $name | #"
	grep -E '^(panic|FAIL|ok) ' "$log" | sed "s#^#RR $name | #"
}

tests() {
	local name=$1 pkg=$2 re=$3 log=$out/$1-${2##*/}.log
	(cd packages/daemon && go test "$pkg" -vet=off -count=1 -v -timeout 25m -run "^($re)\$" >"$log" 2>&1)
	report "$name/${pkg##*/}" "$log" $?
}

restore() { git checkout -q -- packages/daemon && git diff --quiet -- packages/daemon || { say "RESTORE FAILED; stopping"; exit 3; }; }

control() {
	local name=$1 pkg=$2 re=$3
	if ! git apply "$here/patches/$name.patch"; then
		say "RESULT $name: the patch did not apply"
		return
	fi
	say "applied $name: $(git diff --stat -- packages/daemon | tail -1)"
	tests "$name" "$pkg" "$re"
	restore
}

vetbuild() {
	local name=$1 log=$out/$1-vetbuild.log rc
	(cd packages/daemon && go build ./... && go vet ./internal/daemon/ ./internal/runtime/sandbox/ ./internal/store/ ./internal/supervise/) >"$log" 2>&1
	rc=$?
	say "RESULT vetbuild/$name exit=$rc lines=$(wc -l <"$log")"
	head -60 "$log" | sed "s#^#RR vetbuild/$name | #"
}

vetbuild head
tests green $dmn "$order2|$launch|$start"
tests green $sb "$sweep|$next"
(cd packages/daemon && go test $sb -count=1 -timeout 25m -v >"$out/whole-sandbox.log" 2>&1)
report whole-sandbox "$out/whole-sandbox.log" $?
tests related $dmn "$related"

if git apply "$here/patches/zz-to-red.patch"; then
	say "red: the base's code in place: $(git diff --stat -- packages/daemon | tail -1)"
	tests red $dmn "$order2|$launch|$start"
	tests red $sb "$sweep|$next"
	restore
else
	say "RESULT red: the patch did not apply"
fi

control C1-cleanup-ignores-wait $dmn "$order2"
control C2-launch-retree-unguarded $dmn "$launch"
control C3-outbox-retree-unguarded $dmn "$start"
control C4-sweep-skips-stranded $sb "$sweep"
control C5-launch-keeps-refused-guest $sb "$next"
say "done"
