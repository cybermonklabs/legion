# Sourced by run.sh. Rows of run p2k1: part two (p2b-k, 29 commits) on #18515's candidate head e75538db.
#   green:    vet, whole supervise/store/sandbox packages, part two's daemon tests by name, rule A's daemon set;
#   controls: each patch puts one repair back at the head, and the tests it guards must FAIL;
#   red:      each red-first test commit before its fix (rows_items.sh), and the gap test at the base.
BASE=e75538dbded1d69ff8aa29a9d8018bf6b871d93f
. "$here/rows_items.sh"

gap='TestAWriteThatCommitsAfterTheHomeReadMeetsNoDeleteDecidedOnThatRead'
hold='TestAMoveOfAnIssueWaitsForTheActOnItsHome'
c2='TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunTheClaimHoldsEndsIt'
f2sup='TestAWorkerWhosePodDiesAfterItsIssueMovedIsNotChargedForTheLeftTreesRefusal'
f2sb='TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox'
stranded='TestTheOrphanSweepDoesNotWaitOutTheDeleteOfAStrandedWarmPod'

# names FILE...: the top-level tests of the daemon test files FILE (globs allowed), as one alternation.
names() { (cd packages/daemon/internal/daemon && grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' "$@" 2>/dev/null) |
	sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -; }

row_vet() { vetbuild vet "$root" ./internal/store ./internal/runtime/... ./internal/daemon ./internal/supervise ./internal/workflow; }
row_whole-supervise() { gotest whole-supervise "$root" $sup "" -show "$c2|$f2sup|TestAnEndDecidedInATreeTheClaimLeftEndsNothing" -mustpass "$c2|$f2sup"; }
row_whole-store() { gotest whole-store "$root" $st "" -show "$hold" -mustpass "$hold"; }
row_whole-sandbox() { gotest whole-sandbox "$root" $sb "" -show "$gap|$f2sb|$stranded" -mustpass "$gap|$f2sb|$stranded"; }
# Part two's daemon test files (added or changed since BASE), #18515's late-stop test that rule A-1 now carries, and
# the files of G1/G2 (part one's rows) and of the unproved-end notice.
row_daemon-p2() {
	local files list
	files=$(git diff --name-only "$BASE" HEAD -- 'packages/daemon/internal/daemon/*_test.go' | sed 's#^packages/daemon/internal/daemon/##' | tr '\n' ' ')
	list=$(names $files outbox_late_stop_test.go task_launch_moved_reuse_test.go task_launch_recovery_test.go)
	[ -n "$list" ] || { say "ROW daemon-p2: UNKNOWN, no test names"; return; }
	say "daemon-p2 files: $files outbox_late_stop_test.go task_launch_moved_reuse_test.go task_launch_recovery_test.go"
	gotest daemon-p2 "$root" $dmn "$list" -show 'TestALateStopOfTheTreeAnIssueLeftLeavesTheTurnInItsNewTree|TestTheArchitectHearsOnceOfAnEndThatStaysUnproved'
}
# The daemon's existing tests that send or meet ends, closes and releases (rule A's reach), read from their files.
row_daemon-ends() {
	local list
	list=$(cd packages/daemon/internal/daemon && { git grep -l -e 'releaseOutsideForTeam' -e '"tree_close"' -e '"end_session"' -e '"step_stop"' -e 'stopInLeftTree' -e 'stopElsewhere' -e '"pause_stop"' -e 'prepareClaimForStep' -- '*_test.go'; ls pause_*_test.go project_release*_test.go task_retry_launch_test.go task_outside*_test.go outbox_tree_cleanup_test.go 2>/dev/null; } | grep -v -e '_live_test.go$' | sort -u | xargs grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -)
	[ -n "$list" ] || { say "ROW daemon-ends: UNKNOWN, no test names"; return; }
	gotest daemon-ends "$root" $dmn "$list"
}

# The gap: green above (whole-sandbox, whole-store); controls; red at BASE (its test diff without the repair).
row_gap-ctl-runtime() { control gap-runtime-unheld $sb "$gap" -show "$gap" -mustfail "$gap/.+"; }
row_gap-ctl-store() { control gap-store-unlocked $st "$hold" -show "$hold" -mustfail "$hold"; }
row_gap-red-base() { at gap-red-base "$BASE" gap-test-at-base $sb "$gap" -show "$gap" -mustfail "$gap/.+"; }

# Outbox start moves the claim only while the issue is still placed in the tree it read.
ob='TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere'
row_c-RT-outbox() { control RT-outbox-retree-unguarded $dmn "$ob" -show "$ob" -mustfail "$ob/the_issue_moves_back_into_its_old_root's_tree_after_the_start_read_it" -mustpass "$ob/the_issue_stays_in_the_tree_the_start_read"; }

# Part one's G1/G2 rows still catch their faults at this head (rules B and C).
bc='TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo|TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker'
row_c-B-gate-off() { control B-gate-off $dmn "$bc" -show "$bc" -mustfail "TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_the_move's_end_tried_before_the_confirmation_returns" -mustpass "TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker|TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_another_end_before_the_confirmation_returns"; }
row_c-B-no-search() { control B-no-search $dmn "$bc" -show "$bc" -mustfail "TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker/the_daemon_restarts,_then_the_child_moves|TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker/the_child_moves,_then_the_daemon_restarts" -mustpass "TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_the_move's_end_tried_before_the_confirmation_returns"; }
row_c-C-bind() { control C-bind-reverted $dmn "$bc" -show "$bc" -mustfail "TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_another_end_before_the_confirmation_returns" -mustpass "TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker"; }

# Rule A: every end names the run it was decided on (endRun, which replaces #18515's RequestEnd.Tree).
supA="$c2|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch|TestAnEndDecidedInATreeTheClaimLeftEndsNothing"
late='TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree'
lateStop='TestALateStopOfTheTreeAnIssueLeftLeavesTheTurnInItsNewTree'
closeMove='TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
dmnA="$late|$lateStop|TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops|TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning|$closeMove|TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree|TestEverySenderOfAnEndNamesTheRunItWasDecidedOn"
row_c-A-red() {
	control A-red $sup "$supA" -show "$supA" -mustfail 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
	control A-red $dmn "$dmnA" -show "$dmnA" -mustfail "$late|$closeMove"
}
one() { control "$1" "$2" "$3" -show "$3" -mustfail "$3"; }
row_c-A-tree() { one A-C-no-tree-check $dmn "$closeMove"; }
row_c-A-gen() { one A-C-no-generation-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'; }
row_c-A-precut() { one A-C-no-precut-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'; }
row_c-A-inlock() {
	one A-C-no-inlock-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
	one A-C-no-inlock-check $dmn "$late|$closeMove"
}
row_c-A-unnamed() { one A-C-unnamed-is-base $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'; }
row_c-A-carry() { control A-C-no-carry $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch' -show 'TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch' -mustfail 'TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch'; }
row_c-A-movedin() { one A-C-moved-in-not-business-removed $dmn "$late"; }
row_c-A-refusal() { one A-C-refusal-dropped $dmn 'TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops'; }
row_c-A-scan() { one A-C-scan $dmn 'TestEverySenderOfAnEndNamesTheRunItWasDecidedOn'; }
row_c-A-pause() { one A-C-pause-named $dmn 'TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning'; }
row_c-A-treeclose() { one A-C-treeclose-unnamed $dmn "$closeMove"; }
row_c-A-release() { one A-C-release-first $dmn "$closeMove"; }
row_c-A-standing() { one A-C-no-left-standing $dmn 'TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree'; }

# Rule D and S2.
row_c-D-relabel() { one D-relabel-second-read $sb 'TestAWorkerThatStopsAsTheMovedChildsTreeOpensDuringItsLaunchTakesNoPodWithIt'; }
row_c-D-leftlive() { one D-left-tree-live-reread $sb 'TestALaunchOfATreeTheMovedChildLeftIsRefusedOnTheStateOfOneRead'; }
row_c-D-sweep() { one D-sweep-locked-treelive $sb 'TestTheOrphanSweepKeepsASandboxThatOnlyTwoStatesTogetherWouldDelete'; }
row_c-S2() { one S2-no-reauthorize-first $sb 'TestASuspensionOfATreeTheSandboxNoLongerCarriesEndsOnceItsRowNoLongerApplies'; }

# Tree closes (INFRA-10020 point 3), the lingering root, S3.
s4='TestATreesCloseLeavesTheRunOfAStartWrittenAfterTheCloseWasDecided'
lateClaim='TestATreeCloseStopsAWorkerStoredAfterItsCloseRowsWereQueued'
row_c-Q-unnamed() { control Q-no-unnamed-close $dmn "$lateClaim|$s4" -show "$lateClaim|$s4" -mustfail "$lateClaim|$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_worker's_run_that_started_after_it" -mustpass "$s4/the_close_that_reserves_the_tree's_cleanup_leaves_the_retro_that_started_after_it"; }
row_c-Q-retro() { control Q-retro-not-skipped $dmn "$s4" -show "$s4" -mustfail "$s4/the_close_that_reserves_the_tree's_cleanup_leaves_the_retro_that_started_after_it" -mustpass "$s4/the_close_of_a_lingering_tree_leaves_the_retro_that_started_after_it"; }
row_c-Q-named() { control Q-named-outdated-skipped $dmn "$s4" -show "$s4" -mustfail "$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_worker's_run_that_started_after_it" -mustpass "$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_run_that_started_before_it"; }
row_c-L-linger() { one L-linger-hold-off $dmn 'TestAChildsOwnTaskEventStartsNoWorkerWhileItsRootClosedAsDoneLingers'; }
row_c-S3() { one S3-handover-closed-kept $st 'TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto'; }

# The retro-pause row passes at the base by reading; these show it can fail.
pauseRetro='TestTheRetroOfAClosedIssueRunsAgainWhenTheEndOfTheStartAPauseCutLandsAfterTheResume'
row_c-PR1() { one PR-C1-no-roster $dmn "$pauseRetro"; }
row_c-PR2() { one PR-C2-over-retro-not-restarted $dmn "$pauseRetro"; }
row_c-PR3() { one PR-C3-late-end-refused $dmn "$pauseRetro"; }

CTLS="gap-ctl-runtime gap-ctl-store c-RT-outbox c-B-gate-off c-B-no-search c-C-bind c-A-red c-A-tree c-A-gen c-A-precut c-A-inlock c-A-unnamed c-A-carry c-A-movedin c-A-refusal c-A-scan c-A-pause c-A-treeclose c-A-release c-A-standing c-D-relabel c-D-leftlive c-D-sweep c-S2 c-Q-unnamed c-Q-retro c-Q-named c-L-linger c-S3 c-PR1 c-PR2 c-PR3 ctl-launch-bound ctl-close-row ctl-cleanup-unnamed ctl-fault2-supervise ctl-fault2-sandbox ctl-stranded ctl-unproved-move"
ROWS="vet whole-supervise whole-store daemon-p2 $CTLS gap-red-base $ROWS_RED whole-sandbox daemon-ends"
