set +e
cd packages/daemon || exit 2
fails=0
run() { # run <check> <package> <pattern>
	local id=$1 pkg=$2 pat=$3
	echo "=== LIST $id $pkg $pat"
	go test -list "$pat" "$pkg" 2>&1 | grep -v -E '^(ok|\?) '
	echo "=== LIST-EXIT $id ${PIPESTATUS[0]}"
	go test -count=1 -v -timeout 20m "$pkg" -run "$pat" 2>&1 | grep -E -- '^(=== RUN|\s*--- (PASS|FAIL|SKIP)|PASS$|FAIL|ok |panic:)|no tests to run|_test\.go:[0-9]+:'
	local rc=${PIPESTATUS[0]}
	echo "=== EXIT $id $rc"
	((rc == 0)) || fails=$((fails + 1))
}
run c-running-issues ./internal/store '^(TestTheMigrationAddsVerifyingAndKeepsEveryRow|TestAReleaseLeavesEachClosedIssueClosed|TestTheWayBackOfDoneByChecks|TestTheWayBackRunsForEachProjectInAnyOrder)$'
run c-contract ./internal/api '^TestAnOlderContractSeesMergingAndNoCloseWait$'
echo "=== CHECKS-DONE fails=$fails"
exit $((fails > 0))
