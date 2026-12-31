# Sourced by run.sh after the head's rows. control NAME PKG RUN MUSTFAIL [MUSTPASS]: the patch .pwctlP2/patches/NAME.patch
# puts one fix back to the base's code; the tests in MUSTFAIL must fail, those in MUSTPASS must pass.

# G5: a reopened root's tree cleanup keeps the tree's Sandboxes (a8e9697c).
g5d='TestATreeCleanupKeepsTheSandboxesOfARootReopenedBeforeItReadsWhereTheyBelong|TestARootReopenedBeforeItsReservedCleanupRunsKeepsItsUnfinishedChild|TestAReopenedRootKeepsTheChildOfItsCancelledHandOver'
g5s='TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot'
control G5-cleanup-ignores-wait $dmn "$g5d" \
	"TestATreeCleanupKeepsTheSandboxesOfARootReopenedBeforeItReadsWhereTheyBelong/the_root_is_reopened_while_its_cleanup_waits_for_its_claims|TestARootReopenedBeforeItsReservedCleanupRunsKeepsItsUnfinishedChild" \
	"TestAReopenedRootKeepsTheChildOfItsCancelledHandOver"
control G5-cleanup-ignores-wait $sb "$g5s" \
	"TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot/cleanup_keeps_the_child's_Sandbox" \
	"TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot/sweep_keeps_the_child's_Sandbox"
control G5-cleanup-ignores-wait $sb "$g5s" \
	"TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot/cleanup_keeps_the_root's_own_Sandbox" \
	"TestATreesEndKeepsTheSandboxesOfARootThatWaitsForItsSlot/sweep_keeps_the_root's_own_Sandbox"

# Retree only while placed (a8e9697c): the launch pass and the outbox start.
control RT-launch-retree-unguarded $dmn 'TestATaskLaunchPutsItsWorkerInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere' \
	"TestATaskLaunchPutsItsWorkerInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere/the_issue_moves_to_a_tree_of_its_own_while_Dispatch_retires_its_ended_launch" \
	"TestATaskLaunchPutsItsWorkerInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere/the_issue_stays_in_the_tree_the_launch_read"
control RT-outbox-retree-unguarded $dmn 'TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere' \
	"TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere/the_issue_moves_back_into_its_old_root's_tree_after_the_start_read_it" \
	"TestAnOutboxStartPutsTheClaimInTheTreeItReadOnlyWhileTheIssueIsStillPlacedThere/the_issue_stays_in_the_tree_the_start_read"

# Stranded warm pods (a8e9697c): the sweep settles them; a launch deletes one that refuses its tree label.
control WP-sweep-skips-stranded $sb 'TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled' \
	"TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled/the_issue_is_in_a_live_tree|TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled/the_issue_is_in_no_tree" \
	"TestTheOrphanSweepSettlesAWarmPodAnIssueAdoptedThatNoLaunchSettled/a_launch_of_the_issue_holds_its_turn"
control WP-launch-keeps-refused-guest $sb 'TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain' \
	'TestANextLaunchWhoseTreeLabelTheAdoptedWarmPodRefusesDoesNotTryThatWarmPodAgain'

# Rules B and C (11b67589, aa3589b5): G1 and G2.
bc='TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo|TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker'
control B-gate-off $dmn "$bc" \
	"TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_the_move's_end_tried_before_the_confirmation_returns" \
	"TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker|TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_another_end_before_the_confirmation_returns"
control B-no-search $dmn "$bc" \
	"TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker/the_daemon_restarts,_then_the_child_moves|TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker/the_child_moves,_then_the_daemon_restarts" \
	"TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_the_move's_end_tried_before_the_confirmation_returns"
control C-bind-reverted $dmn "$bc" \
	"TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo/a_kept_worker,_another_end_before_the_confirmation_returns" \
	"TestAMoveDuringAnUnfinishedLaunchFindsItsProcessBeforeItEndsTheWorker"

# Rule A (end3): every end names the run it was decided on; a tree close names its tree and releases a child's team
# tasks only with its agent; a left tree's end stands only while the issue is away; an end still cuts the start that
# replaces its run.
supA='TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch|TestAnEndDecidedOnTheRunTheClaimHoldsEndsIt'
late='TestALateEndOfAClaimsRunInTheTreeItLeftEndsNotItsRunInTheIssuesTree'
closeMove='TestATreeCloseThatMeetsAChildMovingOutOfTheTreeStopsTheTreesOtherAgentsAndNotTheChilds'
dmnA="$late|TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops|TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning|$closeMove|TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree|TestEverySenderOfAnEndNamesTheRunItWasDecidedOn"
control A-red $sup "$supA" 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control A-red $dmn "$dmnA" "$late|$closeMove"
control A-C-no-tree-check $dmn "$closeMove" "$closeMove"
control A-C-no-generation-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing' 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control A-C-no-precut-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing' 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control A-C-no-inlock-check $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing' 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control A-C-no-inlock-check $dmn "$late|$closeMove" "$late|$closeMove"
control A-C-unnamed-is-base $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing' 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing'
control A-C-no-carry $sup 'TestAnEndDecidedOnARunTheClaimNoLongerHoldsEndsNothing|TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch' 'TestAnEndDecidedOnTheRunARelaunchReplacesEndsTheRelaunch'
control A-C-moved-in-not-business-removed $dmn "$late" "$late"
control A-C-refusal-dropped $dmn 'TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops' 'TestARefusedEndOfAClaimStillInTheTreeItLeftIsDecidedAgainUntilTheClaimStops'
control A-C-scan $dmn 'TestEverySenderOfAnEndNamesTheRunItWasDecidedOn' 'TestEverySenderOfAnEndNamesTheRunItWasDecidedOn'
control A-C-pause-named $dmn 'TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning' 'TestAPauseThatMeetsAClaimMovingToAnotherTreeLeavesNoAgentOfTheProjectRunning'
control A-C-treeclose-unnamed $dmn "$closeMove" "$closeMove"
control A-C-release-first $dmn "$closeMove" "$closeMove"
control A-C-no-left-standing $dmn 'TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree' 'TestAnEndOfTheTreeAnIssueLeftEndsNothingOnceTheIssueIsBackInThatTree'

# Rule D: each act on a Sandbox is decided on one read (cleanup, sweep, launch); S2: a suspension of a tree the
# Sandbox left ends once its row no longer applies.
control D-relabel-second-read $sb 'TestAWorkerThatStopsAsTheMovedChildsTreeOpensDuringItsLaunchTakesNoPodWithIt' \
	'TestAWorkerThatStopsAsTheMovedChildsTreeOpensDuringItsLaunchTakesNoPodWithIt'
control D-left-tree-live-reread $sb 'TestALaunchOfATreeTheMovedChildLeftIsRefusedOnTheStateOfOneRead' \
	'TestALaunchOfATreeTheMovedChildLeftIsRefusedOnTheStateOfOneRead'
control D-sweep-locked-treelive $sb 'TestTheOrphanSweepKeepsASandboxThatOnlyTwoStatesTogetherWouldDelete' \
	'TestTheOrphanSweepKeepsASandboxThatOnlyTwoStatesTogetherWouldDelete'
control S2-no-reauthorize-first $sb 'TestASuspensionOfATreeTheSandboxNoLongerCarriesEndsOnceItsRowNoLongerApplies' \
	'TestASuspensionOfATreeTheSandboxNoLongerCarriesEndsOnceItsRowNoLongerApplies'

s4='TestATreesCloseLeavesTheRunOfAStartWrittenAfterTheCloseWasDecided'
# Q1 (INFRA-10020 point 3): the reserved cleanup closes the claims no close row names (6176a8af, 9655932d).
lateClaim='TestATreeCloseStopsAWorkerStoredAfterItsCloseRowsWereQueued'
control Q-no-unnamed-close $dmn "$lateClaim|$s4" "$lateClaim|$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_worker's_run_that_started_after_it" \
	"$s4/the_close_that_reserves_the_tree's_cleanup_leaves_the_retro_that_started_after_it"
control Q-retro-not-skipped $dmn "$s4" "$s4/the_close_that_reserves_the_tree's_cleanup_leaves_the_retro_that_started_after_it" \
	"$s4/the_close_of_a_lingering_tree_leaves_the_retro_that_started_after_it"
control Q-named-outdated-skipped $dmn "$s4" "$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_worker's_run_that_started_after_it" \
	"$s4/the_close_that_reserves_the_tree's_cleanup_ends_a_run_that_started_before_it"
# Item 2: a member's task start waits while its root closed as done lingers (bcb6f606).
lingerStart='TestAChildsOwnTaskEventStartsNoWorkerWhileItsRootClosedAsDoneLingers'
control L-linger-hold-off $dmn "$lingerStart" "$lingerStart"
# S3: a pending hand-over names no Sandbox home for a closed child (ad6578ea).
s3='TestIssueSandboxHomeIsATreeTheIssueIsInOrCanStillBeAdmittedInto'
control S3-handover-closed-kept $st "$s3" "$s3"

# Pause row: a pause cuts a closed issue's retro start and the end lands after the resume (test only; the row passes
# at the base by reading, so these controls show it can fail).
pauseRetro='TestTheRetroOfAClosedIssueRunsAgainWhenTheEndOfTheStartAPauseCutLandsAfterTheResume'
control PR-C1-no-roster $dmn "$pauseRetro" "$pauseRetro"
control PR-C2-over-retro-not-restarted $dmn "$pauseRetro" "$pauseRetro"
control PR-C3-late-end-refused $dmn "$pauseRetro" "$pauseRetro"

