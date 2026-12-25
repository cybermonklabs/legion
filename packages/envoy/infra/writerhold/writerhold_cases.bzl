"""The parts of //packages/envoy/infra/writerhold:writerhold_test that run its race binary apart.

Each part is a small target of its own that runs writerhold_test's inner Go test, compiled and
linked once, with its own -test.run. writerhold_part_<n>_test runs the top-level tests of
PARTS[n - 1], dealt by their measured run times so that each part stays well under its 60 s
deadline. Each test of SUBTESTS, a (test, prefix, subtests) row, takes longer than one part may,
so it runs one part a subtest: <prefix>_<the subtest's name in lower case, each run of other
characters an underscore>_test. A subtest is its name below the test as go test reads it, the names
of nested t.Run calls joined by /. RUNS holds each part's name and its args, and REQUIRED the
cases each part's run must pass: its top-level tests, or its test and subtest, which its check
(writerhold_parts_check) requires, so a test or subtest a part names that the binary no longer
runs fails that part. writerhold_test itself skips each test NAMED lists and runs the rest.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "selected_cases_check")

PARTS = [
    [
        "TestHoldAbortKilledAroundItsMove",
    ],
    [
        "TestHoldSetsRerunInHeldCountsTheProbeOnlyOnItsRecordedCredential",
    ],
    [
        "TestHoldSetsRerunAfterItsStopIsAdmitted",
    ],
    [
        "TestHoldADiskReadThatFailsAfterTheMoveClaimsNoChange",
        "TestHoldPreflightAnAbsentBucket",
    ],
    [
        "TestHoldSetsRerunAfterARestartPastItsLimit",
        "TestHoldARestoreOverAJournalOfARetiredKeyIsUnknownNamingTheKey",
    ],
    [
        "TestHoldAbortAfterTheProvenDiskIsGone",
        "TestTheBucketReadTakesTheBarrierUnderTheHeldGrant",
    ],
    [
        "TestHoldAbortOverARestoredDisk",
        "TestHoldACensusThatCannotRunSetsNoHold",
    ],
    [
        "TestHoldProveStopsOnAConfigurationReloadAfterProof",
        "TestHoldSetsRerunRefusedByTheProbeCheckWritesItsStop",
    ],
    [
        "TestHoldAFailedReadOfTheRowDuringTheRestart",
        "TestHoldSetsRerunInHeldWithNoAdmittedProbeRecordIsUnknown",
    ],
    [
        "TestHoldARowLostAfterSetsMoveIsRestoredHeld",
        "TestHoldTheCensusReconcilesAStoreOnlyWhereOneSourceNamesIt",
    ],
    [
        "TestHoldRunsNoCallbackAfterAFailedProof",
        "TestStreamInfoIsSentAgainUntilAnswered",
    ],
    [
        "TestHoldTheCensusReportsGoneAndUnreconciledStores",
    ],
    [
        "TestHoldAbortReconcilesTheDaemonStores",
        "TestTheBarrierRemovalIsUnknownUnlessEachBucketIsPurgedOrAbsent",
    ],
    [
        "TestHoldAbortRecordsTheStoresItFoundGone",
        "TestHoldAReleaseKilledBeforeItsDoneEntry",
    ],
    [
        "TestHoldTheCensusReconcilesTheDaemonStoresStreamID",
        "TestHoldReleaseAndAbortRemoveTheBarrierKeyFromEveryBucket",
    ],
    [
        "TestHoldRestartProveAndBarrierCountsTheProbesRefusalOnlyForTheRecordedToken",
        "TestHoldReportStopsOnANoHoldReadReplica",
    ],
    [
        "TestHoldAbortAfterADoneProveWithNoStop",
        "TestHoldTheRestartWaitsForEachStreamsGroup",
        "TestHoldRestoreAfterAnAbortFromPrepareSaysTheCohortIsGone",
    ],
    [
        "TestHoldAProveAfterTheProbeTokenIsRewrittenCompletes",
        "TestHoldReadUnknownAdmitsOnlyTheOperator",
    ],
    [
        "TestHoldTheStreamsCommands",
        "TestHoldStopsWhenAServerRestartIsSkipped",
    ],
    [
        "TestHoldReleaseReadsTheDisksAgainAfterItsMove",
        "TestHoldDiscovery",
    ],
    [
        "TestHoldAbortAndReleaseCutAfterTheirMoveLeaveTheirIntentForTheirRerun",
        "TestHoldBrokerCheckAndSetReadTheServingBrokerThroughOneFunction",
    ],
    [
        "TestHoldTheProbe",
        "TestHoldAnAbortKilledBeforeItsDoneEntry",
    ],
    [
        "TestHoldTheCensusListsInsideTheMetaBarrier",
        "TestHoldARenderFindingAfterTheMoveIsNoDiskChange",
    ],
    [
        "TestHoldSetWaitsAnAuthTimeoutAfterTheRowIsHeld",
        "TestHoldTheCensusReadsTheDaemonFamiliesFromTheCutoverRows",
    ],
    [
        "TestHoldARestartPastItsLimit",
        "TestHoldAProveRefusedByTheProbeCheckWritesItsStop",
    ],
    [
        "TestHoldReadAFailureAtTheOperatorsReconnect",
        "TestHoldTheReplySubject",
    ],
    [
        "TestHoldSetNamesHowToRemoveAProtectedStreamsRepublish",
        "TestHoldTheCensusReadsTheRecordedFreshNames",
        "TestHoldTheUpdateMakesNoCopiedBucket",
    ],
    [
        "TestHoldTheStreamsUpdateStopsThroughRunHeld",
        "TestHoldReleaseAfterAStreamsCensus",
        "TestHoldNoCommandAfterTheHoldEnded",
    ],
    [
        "TestHoldAHeldCommandSettingAPreparedHoldWritesTheSetsDoneEntry",
        "TestHoldTheCensusReadsTheFreshNamesAfterItsBarrier",
        "TestTheCensusAcceptsADeclaredAbsentStreamThatStreamListAnswersMissing",
    ],
    [
        "TestHoldRefusesEveryOtherWriter",
        "TestHoldTheServingBrokerOnTwoClusters",
        "TestHoldReportPagesPastOneServersLimit",
    ],
    [
        "TestHoldAbortBeforeAnyProve",
        "TestAHostWithNoPersistentDisksRefusesHubRestore",
        "TestHoldStopsOnAnAllowedServerOriginatedWrite",
    ],
    [
        "TestHoldAHeldConnectionExpires",
        "TestHoldAnUpdateJetStreamCannotPlaceYetIsMadeOncePlacementIsPossible",
        "TestTheCensusAcceptsAMissingNameOnlyWhenNoMemberFindsIt",
    ],
    [
        "TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold",
        "TestHoldAnUpdateJetStreamCanNeverPlaceStopsUnknownNamingTheCode",
        "TestHoldAnOlderJournalPutBackIsUnknown",
        "TestTheMetaBarrierListsAgainAfterTheMetaLeaderChanges",
        "TestHoldReportAPausedOperatorConnect",
    ],
    [
        "TestHoldStopsWhenAStreamBarrierIsSkipped",
        "TestHoldAHeldCommandsSetRerunRefusedByTheProbeCheckWritesItsStop",
        "TestHoldReadTheRedTeamsSchedule",
        "TestHoldReleasesWrite",
        "TestDialObserverRecordsRealReconnectAndRefusedAuthorization",
        "TestTheBarrierRemovalSkipsAnAbsentBucket",
        "TestHoldNothingTrustedIsInNATS",
    ],
    [
        "TestHoldTheCensusTakesEveryFamilyFromTheCutoverRows",
        "TestHoldACensusStopNamesEveryChangeItLeft",
        "TestHoldTheStreamsWordsRunOnlyInTheirHolds",
        "TestHoldARowLostInPrepareAfterAKilledReleaseIsRestoredReleased",
        "TestHoldTheProbesFirstRunMustConnect",
        "TestHoldARestoreOverAnUnsignedDoneRecordIsUnknownNamingTheRepair",
        "TestHoldTheReadFlag",
        "TestHoldRestoreARowLostOutsideAHold",
    ],
    [
        "TestHoldASecondHoldAndStaleIds",
        "TestHoldAbortOfAPreparedHoldWithNoJournal",
        "TestHoldAbortRefusesARowRolledBackToPrepare",
        "TestThePostcheckReadsTheCensusAgainWhileItIsNotWhole",
        "TestHoldABootstrapAfterALossMidHoldIsRefused",
        "TestHoldPreparePrintsTheHoldIdAloneOnStdout",
        "TestTwoHoldsInARowLeaveOneBarrierRecordOnAThreeCopyBucket",
        "TestTheBucketReadTakesTheBarrierUnderTheHeldGrantOnEveryCopiedBucket",
        "TestTheReplicasUpdateIsSentAgainUntilAnswered",
    ],
    [
        "TestHoldReportAFiniteTransient",
        "TestHoldAServerThatKeepsItsId",
        "TestTheMetaBarrierIsAStreamCreatedListedAndDeleted",
        "TestHoldReportContinuousChurn",
        "TestRetryPlacement",
        "TestHoldReadAFailureAfterHeldIsUnknown",
        "TestHoldEveryRowIsSigned",
        "TestHoldARowLostInPrepareIsRestoredReleased",
        "TestHoldRestoreWithNoHoldAfterAPrepareNamesTheHold",
        "TestHoldReportAnAuthReplicaNotHoldAware",
        "TestHoldAHoldAbortedFromPrepareIsRestoredReleased",
    ],
    [
        "TestHoldReleaseOfARowRestoredFromPrepareNamesAbort",
        "TestHoldARefusedPrepareOrSetReachesNoHub",
        "TestHoldRestoreWithNoHoldAfterAHeldEntryNamesTheRoutesAnswer",
        "TestHoldARowLostAfterSetsIntentInPrepareIsRestoredReleased",
        "TestHoldReportABlindReadingIsUnknown",
        "TestHoldARowLostInPrepareBeforeItsJournalIsRestoredAndAborted",
        "TestHoldReportASecondOperator",
        "TestHoldReportOnlyTheCallerAndTheAuthService",
        "TestHoldBrokerCheckSendsTheBrokerNoRequestAndTheAPIServerNoWrite",
        "TestHoldRestoreOfAnIdNoHoldLeftIsRefused",
        "TestHoldReportTheCallerAfterItsReconnect",
        "TestTheProbeCheckIsUnknownWithinTheBoundWhenTheIssuerNeverAnswers",
        "TestReadBucketOnALeaderlessStreamIsUnknownNamingTheLeaderStep",
    ],
    [
        "TestHoldTheLowerRoutesCommandsRunOneAtATime",
    ],
    [
        "TestHoldTheNextHoldsBarriersFitAJustLoweredBucket",
    ],
    [
        "TestHoldEveryCommandThatBeginsAHoldWaitsForAnExitingBuildAndAHubRestoreDoesNot",
    ],
    [
        "TestHoldAStartRefusesEachLiveBuildThatExitsWhenRefused",
        "TestHoldAStartListsSourceBuildsAndRefusesAVersionItCannotRead",
        "TestHoldARefusedStartLeavesTheRowReleasedAndTakesNoHoldID",
        "TestHoldOnlyARecoveryStartsOverABuildThatExitsOrAnUnreadRegistry",
    ],
    [
        "TestHoldAStartReadsTheSessionsWithOneGetForEachUntilNoneFollows",
        "TestHoldAReadOfTheSessionsThatDoesNotReachTheEndIsNoReading",
        "TestHoldAReadOfTheSessionsThatTheGrantRefusesNamesItsSubject",
        "TestHoldAStartReadsEverySessionThroughAnImportThatPassesOneReply",
    ],
    [
        "TestHoldReleaseRefusedUntilComplete",
    ],
    [
        "TestHoldTheFirstHoldOfAHubWithNoJournaledLimit",
    ],
    [
        "TestHoldMeasurePrintsTheLargestMessageAsTheStreamsLimitCountsIt",
    ],
    [
        "TestHoldMeasureReadsWhileWritersWriteAndLeavesNoConsumer",
        "TestHoldMeasureOfAnEmptyStreamNamesNoLargestMessage",
    ],
    [
        "TestHoldMeasureRefusesAReadThatIsNotWhole",
    ],
    [
        "TestHoldMeasureEndsItsHoldWhenItIsInterrupted",
        "TestHoldAMeasureHoldIsNeverSet",
    ],
    [
        "TestHoldMeasureIsRefusedUnderTheReleasedGrant",
    ],
    [
        "TestHoldMeasureReadsMoreThanTheHubMayOweIt",
    ],
    [
        "TestHeldDeleteReplacesAConsumerUnlikeItsRow",
    ],
    [
        "TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain",
    ],
    [
        "TestHeldDeleteLeavesTheApplyToItsCaller",
    ],
    [
        "TestHeldDeleteDeletesAtLimitsRetentionAlone",
    ],
    [
        "TestHeldDeleteARerunFinishesAKilledRun",
    ],
    [
        "TestHeldDeleteARerunSetsAHoldThatItsKilledRunPrepared",
    ],
    [
        "TestMutantJudgesTheExitCode",
        "TestMutantKeepsTheCronJobsArgs",
        "TestMutantIgnoresTheDeny",
        "TestMutantTakesTheWildcard",
        "TestMutantRunsWithoutAnInventory",
        "TestMutantTakesNoForm",
        "TestMutantANewFlag",
        "TestMutantDoesNothing_Refuses",
        "TestMutantDoesNothing_Inputs",
        "TestMutantSilentPodDeniesAll",
        "TestMutantPassesOverAnUnreadPod",
        "TestMutantNoSecondRead",
        "TestMutantUnionOfTheLists",
        "TestMutantReadsEveryAuthService",
    ],
    [
        "TestMutantReadsThePodsLabel",
    ],
    [
        "TestMutantAbsentLabelIsAnyKey",
    ],
    [
        "TestMutantKeyAlone",
    ],
    [
        "TestMutantReplaceAlone",
    ],
    [
        "TestMutantMissingIsAnError",
    ],
    [
        "TestMutantMissingIsKept",
    ],
    [
        "TestMutantDeletesAMatchingConsumer",
    ],
    [
        "TestMutantNoRetentionRead",
    ],
    [
        "TestMutantReportsAfterTheDelete",
    ],
    [
        "TestMutantAppliesFirst",
    ],
    [
        "TestMutantAppliesWithoutTheRunInput",
    ],
    [
        "TestMutantSkipsTheReadBackWhereKept",
    ],
    [
        "TestMutantOwesTheRunInputAlways",
    ],
    [
        "TestMutantForgetsTheDoneEntry",
    ],
    [
        "TestMutantNamesNoHold",
    ],
    [
        "TestMutantJudgesTheExitCodeInTheRoute",
    ],
    [
        "TestMutantInheritsTheRunInput",
    ],
    [
        "TestMutantDoesNothing_Replaces",
    ],
    [
        "TestMutantDoesNothing_OnlyWhere",
    ],
    [
        "TestMutantDoesNothing_Caller",
    ],
    [
        "TestMutantDoesNothing_Limits",
    ],
    [
        "TestMutantDoesNothing_Killed",
    ],
    [
        "TestMutantDoesNothing_Prepared",
    ],
]

SUBTESTS = [
    (
        "TestHoldAProveCountsTheProbesRefusalOnlyForTheRecordedToken",
        "writerhold_probe_token",
        [
            "the recorded token",
            "a credential the hub refuses for its own reason",
            "the recorded account and audience, another token",
        ],
    ),
    (
        "TestHoldEveryExitAfterAnIntentWritesItsStop",
        "writerhold_every_exit",
        [
            "hold set, its done entry",
            "hold prove, its done entry",
            "hold abort, its journal read after its intent",
            "hold release, its journal read after its intent",
            "hold abort of a row restored released from prepare, its cohort delete",
            "a held command, its done entry",
            "a held command's rerun, its connect before its admission",
        ],
    ),
    (
        "TestHoldReleaseAndAbortWithAnAbsentBucket",
        "writerhold_absent_bucket",
        [
            "envoy_session_consumers/release",
            "envoy_session_consumers/abort",
            "envoy_roles/release",
            "envoy_roles/abort",
        ],
    ),
    (
        "TestHoldAProveCountsARewrittenTokenOnlyForTheRecordedIdentity",
        "writerhold_rewritten_token",
        [
            "the token hold set admitted",
            "a rewrite of the same identity",
            "another subject",
            "another audience",
            "another issuer",
            "a signature the issuer's key did not make",
            "a rewrite that lapses within the probe's timeout",
            "a rewrite while the issuer's discovery document cannot be read",
            "a rewrite while the issuer's key set cannot be read",
        ],
    ),
    (
        "TestHoldReleaseAndAbortStayHeldWhenTheBarrierRemovalFails",
        "writerhold_removal_fails",
        [
            "release/a bucket that exists answers not found from one member",
            "release/the STREAM.INFO of an unlisted bucket answers an error",
            "release/a purge refused",
            "abort/a bucket that exists answers not found from one member",
            "abort/the STREAM.INFO of an unlisted bucket answers an error",
            "abort/a purge refused",
        ],
    ),
    (
        "TestHoldACrashedAbortIsRerunWhole",
        "writerhold_crashed_abort",
        [
            "the control: the rerun's reconcile leaves a store unreconciled",
            "the rerun reconciles and releases",
        ],
    ),
    (
        "TestHeldLowerRoute",
        "writerhold_lower_route",
        [
            "a lowering that fits",
            "a bucket that holds more",
            "a count lowering with no barrier",
            "a lower age",
            "an owed message size",
        ],
    ),
    (
        "TestHoldAnInterruptedLowerRouteEndsItsHold",
        "writerhold_interrupted_route",
        [
            "as the row moves to prepare",
            "as hold set begins",
            "as the lowering begins",
            "between the capture and the lowering",
        ],
    ),
]

_RUNS_GIT = [
    "TestMutantJudgesTheExitCode",
    "TestMutantKeepsTheCronJobsArgs",
    "TestMutantIgnoresTheDeny",
    "TestMutantTakesTheWildcard",
    "TestMutantRunsWithoutAnInventory",
    "TestMutantTakesNoForm",
    "TestMutantANewFlag",
    "TestMutantDoesNothing_Refuses",
    "TestMutantDoesNothing_Inputs",
    "TestMutantSilentPodDeniesAll",
    "TestMutantPassesOverAnUnreadPod",
    "TestMutantNoSecondRead",
    "TestMutantUnionOfTheLists",
    "TestMutantReadsEveryAuthService",
    "TestMutantReadsThePodsLabel",
    "TestMutantAbsentLabelIsAnyKey",
    "TestMutantKeyAlone",
    "TestMutantReplaceAlone",
    "TestMutantMissingIsAnError",
    "TestMutantMissingIsKept",
    "TestMutantDeletesAMatchingConsumer",
    "TestMutantNoRetentionRead",
    "TestMutantReportsAfterTheDelete",
    "TestMutantAppliesFirst",
    "TestMutantAppliesWithoutTheRunInput",
    "TestMutantSkipsTheReadBackWhereKept",
    "TestMutantOwesTheRunInputAlways",
    "TestMutantForgetsTheDoneEntry",
    "TestMutantNamesNoHold",
    "TestMutantJudgesTheExitCodeInTheRoute",
    "TestMutantInheritsTheRunInput",
    "TestMutantDoesNothing_Replaces",
    "TestMutantDoesNothing_OnlyWhere",
    "TestMutantDoesNothing_Caller",
    "TestMutantDoesNothing_Limits",
    "TestMutantDoesNothing_Killed",
    "TestMutantDoesNothing_Prepared",
    "TestHeldDeleteReplacesAConsumerUnlikeItsRow",
    "TestHeldDeleteDeletesOnlyWhereTheJobRunsAgain",
    "TestHeldDeleteLeavesTheApplyToItsCaller",
    "TestHeldDeleteDeletesAtLimitsRetentionAlone",
    "TestHeldDeleteARerunFinishesAKilledRun",
    "TestHeldDeleteARerunSetsAHoldThatItsKilledRunPrepared",
]

NAMED = [name for cases in PARTS for name in cases] + [test for test, _, _ in SUBTESTS]

_METACHARACTERS = "\\.+*?()|[]{}^$"

def _literal(name):
    """The regular expression that matches name alone, each space an underscore as go test writes it."""
    pattern = ""
    for character in name.replace(" ", "_").elems():
        pattern += "\\" + character if character in _METACHARACTERS else character
    return pattern

def _slug(subtest):
    slug = ""
    for character in subtest.lower().elems():
        if character.isalnum():
            slug += character
        elif not slug.endswith("_"):
            slug += "_"
    return slug.strip("_")

def _subtest_run(test, subtest):
    """The -test.run argument that runs test's subtest alone: each level anchored, quoted for
    Bazel's Bourne-shell tokenizing of a test's args, and each $ written $$ for its make variables."""
    levels = [test] + subtest.split("/")
    return shell.quote("/".join(["^%s$" % _literal(level) for level in levels]).replace("$", "$$"))

def _selections():
    selections = {}
    for index, cases in enumerate(PARTS):
        selections["writerhold_part_%d_test" % (index + 1)] = (["-test.run", anchored(cases)], cases)
    for test, prefix, subtests in SUBTESTS:
        for subtest in subtests:
            selections["%s_%s_test" % (prefix, _slug(subtest))] = (
                ["-test.run", _subtest_run(test, subtest)],
                [test, "%s/%s" % (test, subtest.replace(" ", "_"))],
            )
    return selections

_SELECTIONS = _selections()

RUNS = {name: args for name, (args, _) in _SELECTIONS.items()}

REQUIRED = {name: cases for name, (_, cases) in _SELECTIONS.items()}

def writerhold_test_parts():
    """Declare each part of RUNS as a shared part of writerhold_test, written before it in the
    package, with the check that it passes the cases REQUIRED names."""
    selected_cases_check(
        name = "writerhold_parts_check",
        cases = REQUIRED,
    )
    for name, args in RUNS.items():
        go_test_part(
            name = name,
            of = "writerhold_test",
            args = args,
            check = ":writerhold_parts_check",
            shared = True,
            tools = ["git"] if any([case in _RUNS_GIT for case in REQUIRED[name]]) else [],
        )
