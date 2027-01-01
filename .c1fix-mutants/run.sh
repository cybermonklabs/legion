#!/usr/bin/env bash
# Runs the new C1-fix tests at the checked-out tree, then each mutant in turn (git apply, go test, git apply -R).
# With RT_SECOND_ROOT (the base tree db2c725d), also runs the base controls. Each section is fenced by
# "=== C1FIX BEGIN <name>" and "=== C1FIX END <name> exit=<go test exit>".
set -u -o pipefail
root=$(pwd)
M="$root/.c1fix-mutants"
echo "C1FIX env names: $(env | cut -d= -f1 | grep -E -i 'pg|postgres|database|nats|legion_test' | sort | tr '\n' ' ')"

wfM3='^TestTheBootRepairDoesNotStartAgainAnOwnerWhoseBudgetRanOutAtItsAcceptance$'
wfM4='^TestAChildsOwnerWhoseBudgetRanOutAtItsAcceptanceTellsTheArchitectAboveItDoesNotStartAgain$'
svWin='^TestARootArchitectsFailureAfterReadyCountsUnlessItsRunStayedUpForTheWindow$'
svDeath='^TestAnEvictionWithNoDisruptionTargetIsChargedADeathAndFailsTheClaimAtTheThird$'
svHeld='^(TestARootArchitectsHeldRefreshHoldEndsOnceTheRefreshRowIsGone|TestTheRootArchitectWithAHeldRefreshRetriesAfterItsLaunchFailureWindow|TestTheRootArchitectWhoseHeldRefreshCannotBeReadFailsAtItsLaunchLimit)$'
svCred='^TestAHeldLaunchOfNoStartsWorkFailsAtItsBound$'

section() { # name dir pkg regex
	echo "=== C1FIX BEGIN $1"
	(cd "$2/packages/daemon" && go test "$3" -run "$4" -count=1 -v -timeout 20m 2>&1)
	rc=$?
	echo "=== C1FIX END $1 exit=$rc"
}

mutant() { # name tree pkg regex
	if ! git -C "$2" apply "$M/$1.patch"; then
		echo "=== C1FIX APPLY FAILED $1 in $2"
		return
	fi
	section "$1@$(basename "$2")" "$2" "$3" "$4"
	git -C "$2" apply -R "$M/$1.patch" || echo "=== C1FIX REVERT FAILED $1 in $2"
}

section "green-workflow" "$root" ./internal/workflow "^(${wfM3#^}|${wfM4#^})"
section "green-supervise" "$root" ./internal/supervise "^(${svWin#^}|${svDeath#^}|${svHeld#^}|${svCred#^})"
mutant m3 "$root" ./internal/workflow "$wfM3"
mutant m4 "$root" ./internal/workflow "$wfM4"
mutant m4w "$root" ./internal/supervise "$svWin"
mutant m5 "$root" ./internal/supervise "$svDeath"
mutant m7 "$root" ./internal/supervise "$svHeld"
mutant m3w "$root" ./internal/supervise "$svCred"
if [ -n "${RT_SECOND_ROOT:-}" ]; then
	echo "C1FIX second root: $RT_SECOND_ROOT at $(git -C "$RT_SECOND_ROOT" rev-parse HEAD 2>&1)"
	mutant m5 "$RT_SECOND_ROOT" ./internal/supervise "$svDeath"
	mutant m3w "$RT_SECOND_ROOT" ./internal/supervise "$svCred"
fi
echo "C1FIX done"
