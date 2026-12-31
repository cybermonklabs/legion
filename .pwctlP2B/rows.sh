# Sourced by run.sh. Rows of run p2b-gap1: the home-read-to-delete gap commit on #18515's head 5663cf7b, and the
# causes of run p2ctl1's failures at part two's old head e564cb19.
BASE=5663cf7b1be36aa90e026329b74fe1bc1a7687cf
MAIN=fa2583ad27de97910bf0e83e23fe8c0126e393ec # the main that BASE merged
P2=e564cb19a6c4649c38285fbc2e57fa0ec12b4b65   # part two's old head (run p2ctl1)
ROWS="vet gap-head whole-sandbox whole-store daemon-fakes gap-ctl-runtime gap-ctl-store gap-red-base gap-red-main diag-b diag-c"

gap='TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatRead'
gapSubs="$gap/.+"
hold='TestAMoveOfAnIssueWaitsForTheActOnItsHome'
mainGap='TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatReadOnMain'

row_vet() { vetbuild vet "$root" ./internal/store ./internal/runtime/sandbox ./internal/daemon; }
row_gap-head() {
	gotest gap-head-sandbox "$root" $sb "$gap" -show "$gap" -mustpass "$gap|$gapSubs"
	COUNT=3 gotest gap-head-store "$root" $st "$hold" -show "$hold" -mustpass "$hold"
}
row_whole-sandbox() { gotest whole-sandbox "$root" $sb "" -show "$gap"; }
row_whole-store() { gotest whole-store "$root" $st "" -show "$hold"; }
row_daemon-fakes() {
	local names
	names=$(cd packages/daemon/internal/daemon && grep -hoE '^func (Test[A-Za-z0-9_]+)\(' burstable_kind_test.go controller_sweep_test.go | sed -E 's/^func (Test[A-Za-z0-9_]+)\(/\1/' | sort -u | paste -sd'|' -)
	[ -n "$names" ] || { say "ROW daemon-fakes: UNKNOWN, no test names"; return; }
	gotest daemon-fakes "$root" $dmn "$names"
}
row_gap-ctl-runtime() { control gap-runtime-reverted $sb "$gap" -show "$gap" -mustfail "$gapSubs"; }
row_gap-ctl-store() { control gap-store-unlocked $st "$hold" -show "$hold" -mustfail "$hold"; }
row_gap-red-base() { at gap-red-base "$BASE" gap-test-at-base $sb "$gap" -show "$gap" -mustfail "$gapSubs"; }
row_gap-red-main() { at gap-red-main "$MAIN" gap-test-on-main $sb "$mainGap" -show "$mainGap" -mustfail "$mainGap/.+"; }

# p2ctl1 cause (b): the six sandbox tests build cmd/legion (buildLegion), which imports internal/daemon, which does not
# compile at P2 (cause a). They should pass at BASE, fail at P2, and pass at P2 with only the one-argument compile fix.
six='TestTheLaunchAfterAReplacementRestoresTheTestersTaskCopy|TestTheLaunchAfterAReplacementRestoresTheReviewersTaskCopy|TestAKeptVolumeCarriesAGVisorCanarysWorkspaceToItsNextPod|TestATaskRestoreRefusalKeepsTheIssuesVolume|TestAKeptVolumeCarriesAMicroVMIssuesWorkspaceToItsNextPod|TestAMicroVMProjectThatKeepsNoVolumeGivesTheIssuesNextPodAFreshDisk'
row_diag-b() {
	at diag-b-base "$BASE" "" $sb "$six" -show "$six" -mustpass "$six"
	at diag-b-p2 "$P2" "" $sb "$six" -show "$six"
	at diag-b-p2-fixed "$P2" p2-compile-fix $sb "$six" -show "$six" -mustpass "$six"
}
# p2ctl1 cause (c): the four supervise tests at P2 with their whole output, and the two that exist at BASE there.
four='TestARefusedWriteWhoseReadFailsDecidesNothingUntilARead|TestARefusedWriteLeavesTheMachineAsADaemonStartBuildsIt|TestAnEndDecidedOnTheRunTheClaimHoldsEndsIt|TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
row_diag-c() {
	at diag-c-base "$BASE" "" $sup "$four" -show "$four"
	at diag-c-p2 "$P2" "" $sup "$four" -show "$four"
}
