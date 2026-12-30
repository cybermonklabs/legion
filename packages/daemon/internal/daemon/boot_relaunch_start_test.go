package daemon

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp(t *testing.T) {
	t.Parallel()
	ctx := pg.Worker(context.Background(), pg.ClassSupervise)
	pool := isolatedOutboxPool(t)
	st, err := testpg.OpenStore(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	planning := func(key string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
			Tree: key, Title: key, Phase: phase.Planning, Generation: 1, Status: "in_progress", HandedOver: true, Rank: key}
	}
	unfinished, stopped := "LEGION-1", "LEGION-2"
	relaunched := mustClaimToken(t, unfinished, claim.RolePlanner)
	seedWorkflowTreeIn(t, st, "legion", planning(unfinished), supervise.Claim{
		Token: relaunched, Project: "legion", Tree: unfinished, Issue: unfinished, Role: claim.RolePlanner, Generation: 1,
		State: supervise.StateLaunching, PluginContract: api.DaemonAPIVersion(),
		BootTokenHash: supervise.HashBootToken("the previous daemon's launch"), ServingGeneration: 1,
	})
	seedWorkflowTreeIn(t, st, "legion", planning(stopped), supervise.Claim{
		Token: mustClaimToken(t, stopped, claim.RolePlanner), Project: "legion", Tree: stopped, Issue: stopped, Role: claim.RolePlanner,
		Generation: 1, State: supervise.StateQueued, PluginContract: api.DaemonAPIVersion(), Session: "ses_stopped",
	})

	sup := newSupervisor(ctx, st, "legion", "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: fake.NewRuntime(), Conns: fake.NewConns(), Store: st, Specs: outboxSpecs{}, Clock: &hourClock{}, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.LiveClaims(ctx)
	if err != nil {
		t.Fatalf("read the live claims: %v", err)
	}
	restored, err := sup.restore(ctx, stored)
	if err != nil || len(restored) != 1 || restored[0] != relaunched {
		t.Fatalf("restore = %v, %v; want the planner's launch of %s restored as unfinished", restored, err, unfinished)
	}
	machine, _ := sup.Machine(relaunched)
	s := &supervision{log: quietLogger(), supervisor: sup}
	if outcome := s.releaseUnfinishedClaim(ctx, relaunched, machine); outcome != releaseQueued {
		t.Fatalf("the boot's release of the unfinished launch ended %v, want it released to queued for the boot's relaunch", outcome)
	}
	if state, _ := storedState(t, pool, relaunched); state != string(supervise.StateQueued) {
		t.Fatalf("the store holds the released claim %s, want it queued as the boot's fact reads it before the relaunch", state)
	}

	w := &workflowRuntime{}
	w.outboxWake.Store(&outbox{supervisor: sup})
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, BootRelaunches: w.bootRelaunches}, quietLogger(), workflowtest.Core)
	if _, err := intake.ApplyFact(ctx, pool, "daemon", "boot:LEGION:2", intake.DaemonBooted{Boot: 2}, engine); err != nil {
		t.Fatalf("apply the boot: %v", err)
	}

	if got := deliverableStarts(t, pool, unfinished); got != 0 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, whose launch its own relaunch takes up; want none", got, unfinished)
	}
	if got := deliverableStarts(t, pool, stopped); got != 1 {
		t.Errorf("the boot wrote %d start rows for the planner of %s, which a stop left queued; want the one start of its phase", got, stopped)
	}
}

func storedState(t *testing.T, pool *store.Pool, token claim.Token) (string, string) {
	t.Helper()
	var state, session string
	if err := pool.QueryRow(context.Background(), `select state, session from claims where token = $1`, string(token)).Scan(&state, &session); err != nil {
		t.Fatalf("read the stored claim %s: %v", token, err)
	}
	return state, session
}

var aloneParts = map[string][]string{
	"00": {"TestABegunTaskWaitingForAJoinIsPreservedAcrossTheUpgrade", "TestADelayedStopLeavesWorkThatJoinedTheTreeAfterItRunning", "TestAMessageToARootArchitectWhoseOwnExitEndedItsSessionWakesItAndReachesIt", "TestARoleMessageThePauseHeldForARoleItStoppedSurvivesASecondPauseWhoseStopItsResumeCancels", "TestAnIssueThatComesBackIsNotStrandedByTheStartFence", "TestPauseHoldsEveryStart", "TestProjectReleaseKeepsTheCountOfAPodWhoseRoleEndedBeforeItsLastRead", "TestTaskStartDoesNotWaitOnTheLegacyProjectBarrier"},
	"01": {"TestABootResumesASuspendedClaimThatOwnsItsIssuesPhase", "TestAFailedSubArchitectIsRetriedWithFreshBudgetsAtTheChildsNextPhaseStart", "TestAPauseIsRefusedWhileAReleaseRuns", "TestASlowLogReadDoesNotStarveTheReconcile", "TestAnIssueTheListingLeftOutIsOwedAgain", "TestPendingBasisChangesRequestsReachTheRoot", "TestProjectReleaseLeavesAPodWhoseAskItCouldNotWrite", "TestTheAskOfAWorkerWithNoTaskIsAnsweredWhileAnotherWorkerOfItsIssueWaits"},
	"02": {"TestABootRoundIsNotEndedWhileTheRecordCannotBeRead", "TestAFinishedReleaseIsAnsweredWhileItsProjectIsPaused", "TestAPersonsApprovalIsToldFromACarryByDispatchsRecordNotItsReason", "TestAStoppedClaimKeepsItsWaitingLaunchPlaceAcrossDaemonRestart", "TestAnUpgradedDaemonJudgesAReadThatHoldsItsDigestAlone", "TestPendingBasisOnTreesThatRun", "TestProjectReleaseLeavesAPodWhoseAskLandedAtTheBound", "TestTheBootGivesTheChecksTheirGenerationsBeforeTheListingsLeaves"},
	"03": {"TestABootWritesNoStartForALaunchItsOwnRelaunchTakesUp", "TestAForgedDispatchEventAppliesNothing", "TestAPodBuiltBeforeARoleIsKeptWhileItsStartWaits", "TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent", "TestAnotherProjectsIssuesAreNotThisDaemonsToAdmit", "TestPendingBasisRefusesInvalidRequests", "TestProjectReleaseLeavesAPodWhoseAskReachedNoSession", "TestTheBootSweepLeavesAMergedIssueOfAnotherProjectWhereItStands"},
	"04": {"TestACarriedChildsRoleStillInATurnStopsBeforeItsNewTreeLaunches", "TestAGrandchildStopNeedsAStop", "TestAProjectMovesBackToTheFirstCluster", "TestAStoppedStepsRoleStaysStoppedWhenItsIssueLeavesItsTree", "TestArchitectPersonWait", "TestPendingBasisSurvivesARestartAndAHeldRegistration", "TestProjectReleaseLeavesAPodWhoseStopTheStoreDidNotTake", "TestTheCapCountsIssuesAndAParentWaitsForItsChildrenLive"},
	"05": {"TestAChildClosedDoneDeletesItsSandboxWhileItsParentRuns", "TestAHandedOverChildKeepsItsArchitectsSession", "TestAProjectMovesToAnotherClusterAndBack", "TestAStoppedTreeStaysStoppedAcrossARestartAndItsRootsResumeUntilEachIssuesOwnTodo", "TestBasisGateRefusals", "TestPendingBasisUnderANestedAndABackloggedAncestor", "TestProjectReleaseNamesARoundItCouldNotEnd", "TestTheExperimentSetsHowEachIssueIsDone"},
	"06": {"TestAChildsArchitectFirstStartHeldByALingerIsQueuedWhenTheTreeReopens", "TestALingeringProductionCheckerReceivesMessagesAndRunsEachLook", "TestAReadTakesTheLinksOfTheEventsItPassed", "TestATaskAnEarlierReleaseJoinedAndOpenedThePullRequestOfStartsAsPrepared", "TestBlockedIssuesAreNotStartedAgainstScratchDispatch", "TestPendingBasisWaitEndsOnIssueActions", "TestProjectReleaseShowsInTheStateWithItsResult", "TestTheFirstBootOnTheReleaseKeepsEveryWorkingIssueAtItsTurn"},
	"07": {"TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain", "TestAListingLeavesAStopAfterTheMoveItProvesToTheIssueWorker", "TestARelaunchSentenceDeliveryGivesWayToAPhaseWorkersResumeTask", "TestATurnThatStartsWhileTheRecordIsWrittenRefusesTheReplacement", "TestEachWakeReadsWhatItsLossOwes", "TestPendingBasisWaitEndsOnRequestActions", "TestProjectReleaseTakesALeftPodsClaimsOutOfTheirUpdateRound", "TestTheFirstBootRefillsTheCopyFromAListingOnce"},
	"08": {"TestAChildsArchitectsSessionEndsAtTheOwnersBacklogAndItsRerunResumesIt", "TestALocalStopEndsTheGrandchildsSessionOnceAcrossARestart", "TestARelaunchSentenceDeliveryLeavesAPhaseWorkerItsResumeTask", "TestAVerifyingProductionCheckerReceivesMessagesAndRunsEachLook", "TestEveryDoorStartsTheChildsArchitect", "TestPendingBasisWaitsOnTheAncestorRequest", "TestProjectReleaseTakesEachPodOfTheProject", "TestTheMigrationCarriesEachRunningTreesLivenessAndKeepsTheRowsItFinds"},
	"09": {"TestAChildsStartTellsTheArchitectAboveItOnce", "TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent", "TestARelaunchSentenceDeliveryWhoseResultIsStillToComeHandsItsSentenceToAPhaseWorkersResumeTask", "TestAWaitingChildArchitectStartRunsAfterReadmissionWithoutARefRequest", "TestFlowMembershipThroughRunPaths", "TestProjectReleaseAsksARoleThatReportsBackgroundWork", "TestProjectReleaseTakesTheSandboxesItsFirstListDidNotHold", "TestTheMigrationLeavesTheGateOfARootWaitingOnItsFirstApprovalUnopened"},
	"10": {"TestAClaimRetiredForPromptFailuresInAPodOnAnOlderImageComesBackOnTheDaemonsContract", "TestALostSessionBacklogTakesTheIssueOutAsItsEventDoes", "TestAReleaseIsRefusedWhileItsProjectIsPaused", "TestAWaitingProductionCheckerReceivesMessagesAndRunsEachLook", "TestIdleRigAControllerAwayUntilItsClaimIsFreedIsGivenTheHoldOnceItClaimsItsRole", "TestProjectReleaseAsksARoleWhoseSessionTakesItsTopicLate", "TestProjectReleaseWritesAgainAnAskItCouldNotWrite", "TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold"},
	"11": {"TestAClaimWorkingAnEarlierEntryIsSentItsRowsEntryOnceThatTaskIsRetired", "TestALostTodoOnARunningRootIsRecordedOnceWithItsStatusKept", "TestAReplayOfAMoveALevelReadPassedStopsNothing", "TestAnEventsParentIsInTheCopyBeforeItsDecisions", "TestIdleRigAControllerThatReadsNoFrameAndEndsIsGivenTheHoldOnceWhenItComesBack", "TestProjectReleaseAsksEachRoleOfAPodOnce", "TestReadmissionResumesTheClaimsTheTreesCloseSuspended", "TestTheNextBootStartsTheRetrosAgentAProjectReleaseStoppedForItsReport"},
	"12": {"TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce", "TestAMarkWrittenMidTurnEndsNoTurn", "TestAReplayWaitsForTheReleaseOfAHeldRow", "TestAnIssueMovedWhileBootListsIsStillAdmitted", "TestIdleRigANewControllerSessionIsGivenTheHoldItsPredecessorWasAwayFor", "TestProjectReleaseCutsTheControllersTurnAtOnce", "TestTaskAdmissionGrantWakesCurrentIssueAfterCommit", "TestTheTesterReturnsOnlyFailedInputsAndReattestsTheJoinedHead"},
}

func init() {
	part := ""
	for _, arg := range os.Args {
		if name, ok := strings.CutPrefix(arg, "-test.run=TestEachAlone"); ok {
			part = name
		}
	}
	names, ok := aloneParts[part]
	if !ok {
		return
	}
	for _, name := range names {
		began := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		child := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+name+"$", "-test.v", "-test.count=1", "-test.timeout=4m", "-test.paniconexit0")
		child.Stdout, child.Stderr = os.Stdout, os.Stdout
		child.WaitDelay = 10 * time.Second
		err := child.Run()
		cancel()
		verdict := "PASS"
		if err != nil {
			verdict = "FAIL"
		}
		fmt.Printf("\nALONE %s %s %s %v\n", verdict, name, time.Since(began).Round(time.Second), err)
	}
	fmt.Println("ALONE DONE", part, len(names))
	os.Exit(0)
}
