#!/usr/bin/env bash
# Scratch for INFRA-3663 (not for merge): the CI repair outbox's mutants against the green tree.
# A baseline run of each group first; then each Go mutant through go test -overlay, two at a time;
# then each SQL mutant in place, one at a time. A mutant is killed when go test fails.
set -uo pipefail
root=$(pwd -P)
m=$root/outbox-mutants
logs=$(mktemp -d)
cievents_re='^(TestAnAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain|TestAStoredAnswerKeepsItsClaimWhileTheBrokerRefusesItsPublish|TestAStoredAnswerTheBrokerRefusesDoesNotHoldBackTheOthers|TestRefusedStoredAnswersHoldBackNoOtherSubjectPastAReplay|TestAStoredAnswerThatDoesNotDecodeIsSetAside|TestAStoredAnswerTheBrokerMayHaveForgottenIsNotPublishedAgain|TestAStoredAnswerOfAReplacedCopyStreamIsNotPublished|TestAStoredAnswerLeaseCountsFromItsFirstStore|TestANotFoundAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain|TestAReplayedTerminalAnswerLeavesANewerClaim|TestAReplayedAnswerTheHubStoresWithoutItsBodyEndsReads|TestAStoredAnswerIsAppliedAndNotReadAgain|TestANotFoundAnswerEndsReadsAndLeavesTheReceiptUncovered|TestAnOlderGenerationsAnswerStillCovers|TestALossPassWhoseConnectionIsDownEndsWithTheLossAndTheNextPassRepairsTheRange|TestAReplayedAnswerSettlesByTheCopyTheBrokerKept|TestAStoreThatFailsPublishesNothing|TestAStoredAnswerStaysUntilEveryEffectOfItsPublishIsWritten|TestAReplayThatLostItsConnectionEndsThePass|TestASuccessfulPublishStartsTheFailureCountAgain|TestARefusedSubjectWaitsLongerAfterEachFailure|TestRetiringAStoredAnswerLeavesANewerClaim)$'
store_re='^(TestTheCIRepairOutboxDownFileEndsTheLeaseOfAnAnswerStoredWhileItRuns|TestTheReadRoleReadsNoWithheldColumnOnTheNewestSchema)$'
cievents_tests=22
store_tests=2

cd "$root/packages/envoy" || exit 2
go version
env | awk -F= '/^LEGION_TEST_|DATABASE_URL|NATS_URL/ {print "env " $1 " set"}'

# run <name> <group> [overlay]: one go test, its log in $logs/<name>.log, a RESULT line.
run() {
	local name=$1 group=$2 overlay=${3:-} pkg re
	if [[ $group == cievents ]]; then pkg=./internal/dispatch/cievents re=$cievents_re; else pkg=./internal/dispatch/store re=$store_re; fi
	local args=(test -count=1 -timeout=25m -parallel=4 -v -run "$re")
	[[ -z $overlay ]] || args+=(-overlay "$overlay")
	go "${args[@]}" "$pkg" >"$logs/$name.log" 2>&1
	local rc=$?
	local pass fail skip
	pass=$(grep -c -E '^--- PASS: ' "$logs/$name.log")
	fail=$(grep -c -E '^--- FAIL: ' "$logs/$name.log")
	skip=$(grep -c -E -- '--- SKIP: ' "$logs/$name.log")
	{
		printf 'RESULT %s group=%s exit=%s top_pass=%s top_fail=%s skip=%s\n' "$name" "$group" "$rc" "$pass" "$fail" "$skip"
		grep -E -- '--- FAIL: ' "$logs/$name.log" | sed "s/^/  $name /"
		grep -E '^\s+\S+_test\.go:[0-9]+: ' "$logs/$name.log" | head -n 6 | cut -c1-400 | sed "s/^/  $name /"
		if ((rc != 0 && fail == 0)); then tail -n 30 "$logs/$name.log" | sed "s/^/  $name tail /"; fi
	} >"$logs/$name.result"
	echo "$rc" >"$logs/$name.rc"
}

overlay_for() { # name path: write the overlay JSON for a Go mutant
	local name=$1 path=$2 base
	base=$(basename "$path")
	printf '{"Replace":{"%s":"%s"}}\n' "$root/$path" "$m/$name.$base.txt" >"$logs/$name.overlay.json"
	echo "$logs/$name.overlay.json"
}

echo "== baselines"
run baseline-cievents cievents &
run baseline-store store &
wait
cat "$logs/baseline-cievents.result" "$logs/baseline-store.result"
ok=1
for g in cievents store; do
	want=$cievents_tests
	[[ $g == store ]] && want=$store_tests
	read -r rc <"$logs/baseline-$g.rc"
	p=$(grep -c -E '^--- PASS: ' "$logs/baseline-$g.log")
	s=$(grep -c -E -- '--- SKIP: ' "$logs/baseline-$g.log")
	if [[ $rc != 0 || $p != "$want" || $s != 0 ]]; then
		echo "BASELINE $g not clean: exit $rc, $p of $want tests passed, $s skipped"
		ok=0
	fi
done

echo "== Go mutants (overlay, two at a time)"
lanes=0
while read -r name group path; do
	[[ $path == *.go ]] || continue
	run "$name" "$group" "$(overlay_for "$name" "$path")" &
	if ((++lanes >= 2)); then wait -n; ((lanes--)); fi
done <"$m/manifest.txt"
wait

echo "== SQL mutants (in place, one at a time)"
while read -r name group path; do
	[[ $path == *.sql ]] || continue
	cp -- "$m/$name.$(basename "$path").txt" "$root/$path"
	run "$name" "$group"
	git -C "$root" checkout -- "$path"
done <"$m/manifest.txt"
git -C "$root" status --porcelain -- packages/envoy | sed 's/^/STATUS /'

echo "== mutant table"
survivors=0
while read -r name group path; do
	cat "$logs/$name.result"
	read -r rc <"$logs/$name.rc"
	if [[ $rc == 0 ]]; then
		echo "SURVIVED $name"
		survivors=$((survivors + 1))
	elif ! grep -q -E '^--- FAIL: ' "$logs/$name.log"; then
		echo "NO-VERDICT $name: go test failed with no failing test (build failure?)"
		survivors=$((survivors + 1))
	else
		echo "KILLED $name"
	fi
done <"$m/manifest.txt"
echo "SUMMARY baselines_clean=$ok survivors=$survivors mutants=$(awk 'END{print NR}' "$m/manifest.txt")"
((ok == 1 && survivors == 0))
