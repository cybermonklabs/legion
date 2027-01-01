# Sourced by run.sh. Rows of part 2a of #18515 (fix/parent-waits-part-two-a) at its head.
#   green:    vet; the whole supervise, sandbox and store packages; 2a's daemon tests by name, with the tests of its
#             test files and the NATS-only neighbours the local runs could not judge;
#   controls: each patch puts one repair (or one guarded line) back at the head, and the row it guards must FAIL;
#   red:      each red-first test at its fix's parent, i.e. the test commit (rows_items.sh, written by gen_rows.py).
# The whole //packages/daemon/internal/daemon package is a second run (runAll.sh, Bazel), compared by name with the
# base run at #18515's head.
. "$here/rows_items.sh"

# Top-level tests.
moved='TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo'
gap7='TestATaskThatNeedsAnotherSessionDoesNotStartInTheSessionAnEndKept'
r2bRole='TestATaskOfAnotherRoleOfTheSameAgentStartsInASessionOfItsOwn'
r2bSeq='TestAnAgentOfTwoRolesStartsAFreshSessionAtEachChangeOfRole'
unrec='TestALaunchWhoseConfirmedSessionTheDaemonDidNotRecordResumesThatSession'
roleT='TestTwoChecksOfOneKeyTakeTurnsAndAChangeOfRoleStartsASessionOfItsOwn'
held1='TestANativeTaskStartHeldForItsPodsRoundIsNotReadWhileTheRoundIsOpen'
held2='TestANativeTaskStartHeldForItsPodsRoundIsNotTriedAgainByAReadWhileTheRoundIsOpen'
held3='TestANativeTaskStartHeldForItsPodsRoundIsReadOnceWhenTheRoundEnds'
never='TestANativeTaskStartHeldForAPodWhoseRoundItNeverJoinedIsReadWhenThatRoundEnds'
other='TestANativeTaskStartHeldForItsPodTakesNoEndOfARoundOverAnotherPod'
late='TestARetroThatTakesItsPodRoundsOpeningAfterTheRoundEndedLeavesThatRound'
two='TestTwoRetrosThatWaitForAPodReplacedFromOutsideStartOnceOneOfThemIsLost'
outside='TestATaskStartHeldForAPodThatIsReplacedFromOutsideWithNoRoundStartsInTheNewPod'
cred='TestALaunchOfAReroledClaimWritesItsSlotsCredentialAtOnce'
# The NATS-only tests the local runs could not judge (UNKNOWN there), and the unchanged neighbours of the role test.
nats='TestABootResumesASuspendedClaimThatOwnsItsIssuesPhase|TestAPauseStopOwesItsWorkerALaunchOnlyForAHeldLaunchAChargedDeathOrAnUnconfirmedTask|TestAStartOfARoleThePodWasBuiltWithoutWaitsAndIsEndedOrToldOnEveryPath|TestTheClaimViewServesTheRegistrationDeadlineAndTheLaunchFailures'
neigh='TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision|TestTypedTaskLaunchDoesNotBindAnIncompatibleReadyWorker'

# Rows (subtests; go test writes a space as '_').
workheldRow="$moved/a_kept_worker_that_asks_for_its_task_after_the_launch_the_move_refused"
gap6Row="$moved/a_kept_worker,_the_move's_end_after_the_launch_read_the_child's_tree"
g7stop="$gap7/another_model,_after_a_stop_on_request"
g7end="$gap7/another_model,_after_the_end_of_an_idle_release_or_a_move"
g7role="$gap7/another_role_of_the_same_agent,_after_a_stop_on_request"
g7absent="$gap7/an_unfinished_launch_whose_process_the_search_proves_absent"
g7finds="$gap7/an_unfinished_launch_whose_process_the_search_finds"
rKept="$r2bRole/a_reviewer_task_after_the_implementer's_session_that_an_end_kept"
rReady="$r2bRole/a_reviewer_task_after_the_implementer's_ready_session"
rJoin="$r2bRole/a_joiner_task_in_the_implementer's_ready_session"
rArch="$r2bRole/the_architect's_own_acceptance_task_in_its_ready_session"
rtRole="$roleT/a_review_of_role_reviewer"
rtSame="$roleT/a_review_of_the_tester's_own_role"

p2a="$moved|$gap7|$r2bRole|$r2bSeq|$unrec|$roleT|$held1|$held2|$held3|$never|$other|$late|$two|$outside"

# names FILE...: the top-level tests of the daemon test files FILE, as one alternation.
names() { (cd packages/daemon/internal/daemon && grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' "$@" 2>/dev/null) |
	sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -; }

row_vet() { vetbuild vet "$root" ./internal/store ./internal/runtime/... ./internal/daemon ./internal/supervise ./internal/workflow/...; }
row_whole-supervise() { gotest whole-supervise "$root" $sup "" -show "$lt/.*" -mustpass "$lt|$ltA|$ltB|$ltGuard"; }
row_whole-sandbox() { gotest whole-sandbox "$root" $sb "" -show "$cred" -mustpass "$cred"; }
row_whole-store() { gotest whole-store "$root" $st ""; }
# 2a's tests and every test of their files (and of the files of the tests the pod-round worker saw fail at a base),
# with the NATS-only neighbours. Only 2a's tests, their neighbours and the NATS tests must pass; the others are shown.
row_daemon-2a() {
	local files
	files=$(names task_launch_moved_reuse_test.go task_launch_model_reuse_test.go task_launch_one_key_turns_test.go \
		task_production_launch_isolation_test.go task_launch_closed_retro_round_test.go task_launch_closed_retro_test.go \
		podupdate_awaited_pod_test.go)
	gotest daemon-2a "$root" $dmn "$files|$nats|$neigh" -show "$p2a|$nats|$neigh" -mustpass "$p2a|$nats|$neigh"
}

# Controls: control PATCH PKG RUN [report flags].
row_c-workheld() { control P31-1-workheld-no-tree $dmn "$moved" -show "$moved/.*" -mustfail "$workheldRow"; }
row_c-gap7-c1() { control gap7-c1-kept-session-condition $dmn "$gap7" -show "$gap7/.*" -mustfail "$g7stop|$g7end|$g7role|$g7absent"; }
row_c-gap7-c2() { control gap7-c2-endincompatible-kept $dmn "$gap7" -show "$gap7/.*" -mustfail "$g7stop|$g7end|$g7role|$g7absent"; }
row_c-gap7-c3() { control gap7-c3-unfinished-launch-search-first $dmn "$gap7" -show "$gap7/.*" -mustfail "$g7absent|$g7finds"; }
row_c-r2b-c1() { control r2b-c1-role-compare $dmn "$r2bRole|$r2bSeq|$roleT" -show "$r2bRole/.*|$r2bSeq|$roleT/.*" -mustfail "$rKept|$rReady|$r2bSeq|$rtRole" -mustpass "$rtSame"; }
row_c-r2b-c2() { control r2b-c2-definition-role $dmn "$r2bRole" -show "$r2bRole/.*" -mustfail "$rJoin|$rArch"; }
row_c-gap6-c1() { control gap6-guard-c1-ended-launch-delivery-kept $dmn "$moved" -show "$moved/.*" -mustfail "$gap6Row"; }
row_c-gap6-c2() { control gap6-guard-c2-left-process-not-probed $dmn "$moved" -show "$moved/.*" -mustfail "$gap6Row"; }
row_c-unrec-c1() { control unrecorded-c1-resume-needs-saved-session $dmn "$unrec" -show "$unrec" -mustfail "$unrec"; }
row_c-unrec-c2() { control unrecorded-c2-session-not-recorded $dmn "$unrec" -show "$unrec" -mustfail "$unrec"; }
row_c-roletest-c2() { control roletest-c2-no-session-lost-call $dmn "$roleT" -show "$roleT/.*" -mustfail "$rtRole" -mustpass "$rtSame"; }
row_c-roletest-c3() { control roletest-c3-no-reason-in-notice $dmn "$roleT" -show "$roleT/.*" -mustfail "$rtRole" -mustpass "$rtSame"; }
row_c-roletest-sb() { control roletest-sandbox-c1-slot-name-not-spawn-role $sb "$cred" -show "$cred" -mustfail "$cred"; }
row_c-held-reoffer() { control held-reoffer-back $dmn "$held1|$held3" -show "$held1|$held3" -mustfail "$held1|$held3"; }
row_c-held-inround() { control held-inround-hold $dmn "$held2" -show "$held2" -mustfail "$held2"; }
row_c-roundend-members() { control roundend-members-only $dmn "$late|$never" -show "$late|$never" -mustfail "$late|$never"; }
row_c-roundend-unjoined() { control roundend-unjoined-ignored $dmn "$never" -show "$never" -mustfail "$never"; }
row_c-roundend-any() { control roundend-any-round $dmn "$other" -show "$other" -mustfail "$other"; }
row_c-faultone() { control faultone-no-leftpod-walk $dmn "$two|$outside" -show "$two|$outside" -mustfail "$two|$outside"; }

CTLS="c-workheld c-gap7-c1 c-gap7-c2 c-gap7-c3 c-r2b-c1 c-r2b-c2 c-gap6-c1 c-gap6-c2 c-unrec-c1 c-unrec-c2 c-roletest-c2 c-roletest-c3 c-roletest-sb c-held-reoffer c-held-inround c-roundend-members c-roundend-unjoined c-roundend-any c-faultone"
ROWS="vet whole-supervise whole-sandbox whole-store daemon-2a $CTLS $ROWS_RED"

# -a-10 (the INFRA-9239 architect's orders A and B on #18515, 02:33Z): a move between two tasks of one agent key, in
# task_launch_left_tree_test.go, and the implementer's test of the whole move path (task_launch_child_leaves_test.go,
# from f5780a6a). The rig change (closingTreeSetup.nextRole) touches every test of the closing-tree rig's files.
moveTwo='TestAChildThatLeavesItsTreeBetweenTwoTasksOfOneAgentStartsTheSecondAsItNeeds'
childLeaves='TestAChildThatLeavesItsTreeInATurnKeepsItsPodForItsNextTask'
orderA="$moveTwo/a_task_of_another_role_after_the_move"
orderB="$moveTwo/a_launch_whose_confirmed_session_the_daemon_did_not_record,_the_worker_ended_by_the_move"
row_daemon-a10() {
	local files
	files=$(names task_launch_left_tree_test.go task_launch_closing_tree_test.go task_launch_stale_tree_test.go task_launch_child_leaves_test.go \
		task_launch_moved_worker_dies_test.go)
	gotest daemon-a10 "$root" $dmn "$files" -show "$files" -mustpass "$files|$orderA|$orderB|$childLeaves|$movedDies"
}
row_c-orderA-kept() { control gap7-c1-kept-session-condition $dmn "$moveTwo" -show "$moveTwo/.*" -mustfail "$orderA" -mustpass "$orderB"; }
row_c-orderA-role() { control r2b-c1-role-compare $dmn "$moveTwo" -show "$moveTwo/.*" -mustfail "$orderA" -mustpass "$orderB"; }
row_c-orderB-resume() { control unrecorded-c1-resume-needs-saved-session $dmn "$moveTwo" -show "$moveTwo/.*" -mustfail "$orderB" -mustpass "$orderA"; }
row_c-orderB-record() { control unrecorded-c2-session-not-recorded $dmn "$moveTwo" -show "$moveTwo/.*" -mustfail "$orderB" -mustpass "$orderA"; }
ROWS_A10="vet daemon-a10 c-orderA-kept c-orderA-role c-orderB-resume c-orderB-record"
ROWS="$ROWS daemon-a10 c-orderA-kept c-orderA-role c-orderB-resume c-orderB-record"

# -a-11 (the INFRA-9239 architect, 04:49Z and 04:57Z): case (a) of 98b69c31, a moved child's worker that dies starts
# again in its new tree (task_launch_moved_worker_dies_test.go, in row daemon-a10), and the launchTries repair in
# supervise: a launch the runtime refuses with runtime.ErrLaunchOfLeftTree waits at the probe and charges nothing
# (launch_left_tree_test.go, in row whole-supervise; red row red-lefttree at its test commit).
movedDies='TestAMovedChildsWorkerThatDiesStartsAgainInItsNewTree'
lt='TestAClaimLaunchRefusedBecauseItsIssueLeftTheTreeWaitsAtTheProbeChargingNothing'
ltA="$lt/a_claim_with_no_launch_failures"
ltB="$lt/a_child's_architect_whose_restart_holds_launch_failures_one_short_of_the_limit"
ltGuard="$lt/MUSTPASS:_another_launch_error_still_charges_one_launch_failure"
row_c-lefttree-charged() { control lefttree-charged $sup "$lt" -show "$lt/.*" -mustfail "$ltA|$ltB" -mustpass "$ltGuard"; }
row_c-lefttree-chargesnothing() { control lefttree-chargesnothing $sup "$lt" -show "$lt/.*" -mustfail "$ltGuard" -mustpass "$ltA|$ltB"; }
CTLS_A11="c-lefttree-charged c-lefttree-chargesnothing"
ROWS="$ROWS $CTLS_A11"

# -a-14 (the INFRA-9239 architect, 05:51Z, record 33f01ad1 point 17): a task process search finds none in a pod whose
# containers never started (FindTaskProcess, runtime/sandbox/observe.go). The test is in row whole-sandbox; red row
# red-neverstarted at its test commit. ROWS_P17 is the small run of point 17's rows alone.
ns='TestATaskProcessSearchFindsNoneInAPodWhoseContainersNeverStarted'
nsA="$ns/a_pod_whose_node_never_started_its_containers,_older_than_its_start_bound"
nsBound="$ns/MUSTPASS:_the_same_pod_inside_its_start_bound"
nsLost="$ns/MUSTPASS:_a_launcher_that_ran_and_lost_its_connection"
# The neighbours that read FindTaskProcess's refusal or its answer.
nsNeigh='TestNoTaskProcessIsFoundInAPodBuiltWithoutItsSlot|TestALaunchCutWhileItAwaitsItsLauncherSaysItStartedNoProcessAndTheProcessSearchStillRefuses|TestOnlyTheClustersOwnAnswerSaysThatATaskHasNoSandbox|TestSandboxFindsTheRecordedTaskGenerationAfterDaemonRestart|TestAKeptVolumePodWaitsOutADetach'
row_whole-sandbox() { gotest whole-sandbox "$root" $sb "" -show "$cred|$ns/.*" -mustpass "$cred|$ns|$nsA|$nsBound|$nsLost|$nsNeigh"; }
row_c-neverstarted-refuses() { control neverstarted-refuses $sb "$ns" -show "$ns/.*" -mustfail "$nsA" -mustpass "$nsBound|$nsLost"; }
row_c-neverstarted-anysilent() { control neverstarted-anysilent $sb "$ns|$nsNeigh" -show "$ns/.*|$nsNeigh" -mustfail "$nsBound|$nsLost" -mustpass "$nsA"; }
CTLS_P17="c-neverstarted-refuses c-neverstarted-anysilent"
ROWS="$ROWS $CTLS_P17"
ROWS_P17="vet whole-sandbox $CTLS_P17 red-neverstarted"

# -a-15 (the INFRA-9239 architect, 06:16Z): the left-tree launch wait warns once for its tree, then logs at Debug.
ltOnce='TestALaunchRefusedAgainAndAgainBecauseItsIssueLeftTheTreeWarnsOnce'
row_whole-supervise() { gotest whole-supervise "$root" $sup "" -show "$lt/.*|$ltOnce" -mustpass "$lt|$ltA|$ltB|$ltGuard|$ltOnce"; }
row_c-lefttree-warns-each-try() { control lefttree-warns-each-try $sup "$lt|$ltOnce" -show "$lt/.*|$ltOnce" -mustfail "$ltOnce" -mustpass "$lt|$ltA|$ltB|$ltGuard"; }
ROWS="$ROWS c-lefttree-warns-each-try"

# -a-16: the launchTries repair changes TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox (sandbox package,
# relaunch_test.go): a stale tree's start is refused with ErrLaunchOfLeftTree, charged nothing and waits at the probe.
staleTree='TestStaleTreeStartDoesNotWaitToRelabelTheCurrentSandbox'
row_whole-sandbox() { gotest whole-sandbox "$root" $sb "" -show "$cred|$ns/.*|$staleTree" -mustpass "$cred|$ns|$nsA|$nsBound|$nsLost|$nsNeigh|$staleTree"; }
row_c-lefttree-charged-sandbox() { control lefttree-charged $sb "$staleTree" -show "$staleTree" -mustfail "$staleTree"; }
ROWS="$ROWS c-lefttree-charged-sandbox"
