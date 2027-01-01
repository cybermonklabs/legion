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
runs fails that part. writerhold_test itself runs the rest by SKIP, its -test.skip argument, which
takes the tests of PARTS whole and of each test of SUBTESTS the listed subtests alone, so a
subtest added to such a test runs in writerhold_test until a part names it. SKIP takes the tests of
LISTENER_TESTS too: writerhold_listener_test runs them, with the listener's binary, and they are not
in RUNS, since race2153's runs carry no listener. Both checks, writerhold_parts_check and
writerhold_test's writerhold_rest_check, fail a run that skips any case. TAGS are writerhold_test's
tags, which each part takes too.
"""

load("@bazel_skylib//lib:shell.bzl", "shell")
load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "required_cases_check", "selected_cases_check")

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
    ],
    [
        "TestHoldSetsRerunAfterARestartPastItsLimit",
    ],
    [
        "TestHoldAbortAfterTheProvenDiskIsGone",
    ],
    [
        "TestHoldAbortOverARestoredDisk",
    ],
    [
        "TestHoldProveStopsOnAConfigurationReloadAfterProof",
    ],
    [
        "TestHoldAFailedReadOfTheRowDuringTheRestart",
    ],
    [
        "TestHoldARowLostAfterSetsMoveIsRestoredHeld",
    ],
    [
        "TestHoldRunsNoCallbackAfterAFailedProof",
    ],
    [
        "TestHoldAbortReleasesOverEveryCutoverRow",
    ],
    [
        "TestHoldTheCensusReadsTheCutoverRows",
    ],
    [
        "TestHoldRestartProveAndBarrierCountsTheProbesRefusalOnlyForTheRecordedToken",
    ],
    [
        "TestHoldAbortAfterADoneProveWithNoStop",
    ],
    [
        "TestHoldAProveAfterTheProbeTokenIsRewrittenCompletes",
    ],
    [
        "TestHoldTheStreamsCommands",
    ],
    [
        "TestHoldReleaseReadsTheDisksAgainAfterItsMove",
    ],
    [
        "TestHoldAbortAndReleaseCutAfterTheirMoveLeaveTheirIntentForTheirRerun",
        "TestTheMetaBarrierIsAStreamCreatedListedAndDeleted",
    ],
    [
        "TestHoldTheProbe",
        "TestTheBucketReadTakesTheBarrierUnderTheHeldGrantOnEveryCopiedBucket",
    ],
    [
        "TestHoldTheCensusListsInsideTheMetaBarrier",
        "TestTwoHoldsInARowLeaveOneBarrierRecordOnAThreeCopyBucket",
    ],
    [
        "TestHoldSetWaitsAnAuthTimeoutAfterTheRowIsHeld",
        "TestHoldTheReadFlag",
    ],
    [
        "TestHoldARestartPastItsLimit",
        "TestHoldACensusThatCannotRunSetsNoHold",
    ],
    [
        "TestHoldReadAFailureAtTheOperatorsReconnect",
        "TestHoldSetsRerunInHeldWithNoAdmittedProbeRecordIsUnknown",
    ],
    [
        "TestHoldAnOlderJournalPutBackIsUnknown",
    ],
    [
        "TestHoldAnAbortKilledBeforeItsDoneEntry",
        "TestTheMetaBarrierListsAgainAfterTheMetaLeaderChanges",
    ],
    [
        "TestHoldARenderFindingAfterTheMoveIsNoDiskChange",
        "TestStreamInfoIsSentAgainUntilAnswered",
    ],
    [
        "TestHoldAProveRefusedByTheProbeCheckWritesItsStop",
    ],
    [
        "TestHoldTheReplySubject",
        "TestHoldStopsOnAnAllowedServerOriginatedWrite",
    ],
    [
        "TestHoldBrokerCheckAndSetReadTheServingBrokerThroughOneFunction",
        "TestHoldStopsWhenAStreamBarrierIsSkipped",
        "TestHoldPreflightAnAbsentBucket",
    ],
    [
        "TestHoldSetNamesHowToRemoveAProtectedStreamsRepublish",
        "TestHoldAHeldCommandsSetRerunRefusedByTheProbeCheckWritesItsStop",
    ],
    [
        "TestHoldTheCensusReadsTheRecordedFreshNames",
        "TestHoldReadTheRedTeamsSchedule",
    ],
    [
        "TestHoldTheStreamsUpdateStopsThroughRunHeld",
        "TestHoldReleasesWrite",
    ],
    [
        "TestHoldReleaseAfterAStreamsCensus",
        "TestHoldReportPagesPastOneServersLimit",
    ],
    [
        "TestHoldAHeldCommandSettingAPreparedHoldWritesTheSetsDoneEntry",
        "TestDialObserverRecordsRealReconnectAndRefusedAuthorization",
    ],
    [
        "TestHoldTheCensusReadsTheFreshNamesAfterItsBarrier",
        "TestTheCensusAcceptsAMissingNameOnlyWhenNoMemberFindsIt",
    ],
    [
        "TestHoldRefusesEveryOtherWriter",
        "TestTheBarrierRemovalSkipsAnAbsentBucket",
    ],
    [
        "TestHoldTheServingBrokerOnTwoClusters",
        "TestTheCensusAcceptsADeclaredAbsentStreamThatStreamListAnswersMissing",
        "TestTheProbeCheckIsUnknownWithinTheBoundWhenTheIssuerNeverAnswers",
    ],
    [
        "TestHoldAbortBeforeAnyProve",
        "TestHoldTheUpdateMakesNoCopiedBucket",
        "TestHoldReportAPausedOperatorConnect",
    ],
    [
        "TestAHostWithNoPersistentDisksRefusesHubRestore",
        "TestHoldNoCommandAfterTheHoldEnded",
        "TestRetryPlacement",
    ],
    [
        "TestHoldAHeldConnectionExpires",
        "TestHoldAnUpdateJetStreamCanNeverPlaceStopsUnknownNamingTheCode",
    ],
    [
        "TestHoldAnUpdateJetStreamCannotPlaceYetIsMadeOncePlacementIsPossible",
        "TestHoldReportStopsOnANoHoldReadReplica",
    ],
    [
        "TestHoldDiscovery",
        "TestHoldReleaseRefusedUntilComplete",
    ],
    [
        "TestHoldReadUnknownAdmitsOnlyTheOperator",
        "TestTheBarrierRemovalIsUnknownUnlessEachBucketIsPurgedOrAbsent",
    ],
    [
        "TestHoldStopsWhenAServerRestartIsSkipped",
        "TestHoldAReleaseKilledBeforeItsDoneEntry",
    ],
    [
        "TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold",
        "TestHoldReleaseAndAbortRemoveTheBarrierKeyFromEveryBucket",
    ],
    [
        "TestHoldTheRestartWaitsForEachStreamsGroup",
        "TestHoldACensusStopNamesEveryChangeItLeft",
        "TestHoldTheStreamsWordsRunOnlyInTheirHolds",
    ],
    [
        "TestHoldSetsRerunRefusedByTheProbeCheckWritesItsStop",
        "TestHoldARowLostInPrepareAfterAKilledReleaseIsRestoredReleased",
        "TestHoldTheProbesFirstRunMustConnect",
        "TestHoldARestoreOverAnUnsignedDoneRecordIsUnknownNamingTheRepair",
        "TestHoldRestoreARowLostOutsideAHold",
    ],
    [
        "TestHoldASecondHoldAndStaleIds",
        "TestHoldAbortOfAPreparedHoldWithNoJournal",
        "TestHoldAbortRefusesARowRolledBackToPrepare",
        "TestThePostcheckReadsTheCensusAgainWhileItIsNotWhole",
        "TestHoldABootstrapAfterALossMidHoldIsRefused",
        "TestTheReplicasUpdateIsSentAgainUntilAnswered",
    ],
    [
        "TestHoldPreparePrintsTheHoldIdAloneOnStdout",
        "TestHoldReportAFiniteTransient",
        "TestHoldAServerThatKeepsItsId",
        "TestTheBucketReadTakesTheBarrierUnderTheHeldGrant",
        "TestHoldReportContinuousChurn",
        "TestHoldReadAFailureAfterHeldIsUnknown",
        "TestReadBucketOnALeaderlessStreamIsUnknownNamingTheLeaderStep",
    ],
    [
        "TestHoldARestoreOverAJournalOfARetiredKeyIsUnknownNamingTheKey",
        "TestHoldNothingTrustedIsInNATS",
        "TestHoldEveryRowIsSigned",
        "TestHoldARowLostInPrepareIsRestoredReleased",
        "TestHoldRestoreAfterAnAbortFromPrepareSaysTheCohortIsGone",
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
    ],
    [
        "TestHoldBrokerCheckSendsTheBrokerNoRequestAndTheAPIServerNoWrite",
        "TestHoldRestoreOfAMistypedIdKeepsItOffTheRow",
        "TestHoldReportTheCallerAfterItsReconnect",
    ],
    [
        "TestHoldReadTheRestartsWaitEndsWhenAnUnawareReplicaDecidesTheReconnect",
    ],
    [
        "TestHoldSetEndsBeforeTheFirstRestartWhenTheHubListsAStreamStep1ReadAbsent",
        "TestHoldAHeldCommandDoesNotRunOverAListedStreamReadAbsent",
    ],
    [
        "TestHoldReportStopsOnAConnectionCutLogin",
    ],
    [
        "TestHoldACommandThatBeganBeforeATakeoverWritesNothing",
    ],
    [
        "TestHoldReleaseRefusesUntilEveryStoreIsBack",
    ],
    [
        "TestHoldAbortEndsAHoldWithoutTheStoreItNames",
    ],
    [
        "TestHoldEndsWithoutAStoreMadeOnlyOnRequest",
    ],
    [
        "TestHoldReleaseRefusesWithoutAStoreMadeOnRequestThatTheHoldLost",
    ],
    [
        "TestHoldSetWithAnOlderBrokerSaysToDeployTheBrokerFirst",
    ],
    [
        "TestHoldAStoppedReleaseRecordsAnExceptedStoreThatItFinds",
    ],
    [
        "TestHoldAStoppedAbortRecordsAnExceptedStoreThatItFinds",
    ],
    [
        "TestHoldAStoppedHeldCommandRecordsAnExceptedStoreThatItFinds",
    ],
    [
        "TestHoldASetStoppedBeforeItsIntentRecordsAnExceptedStoreThatItFinds",
    ],
    [
        "TestHoldStoresThatCannotBeReadEndNoHold",
    ],
    [
        "TestHoldAStoreThatTheSetsRerunFoundIsMissingWhenItIsGone",
    ],
    [
        "TestHoldAKilledSetsRerunEndsTheExceptionOfAStoreThatItFinds",
    ],
    [
        "TestHoldReleaseEndsAHoldAfterAnAbortRefusedForItsNames",
    ],
    [
        "TestHoldAbortComparesTheStoresByTheJournalOfItsAdmission",
    ],
    [
        "TestHoldAStopNamesWhatARunLeftWhileThisOneStarted",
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
            "a held command, its journal read after its intent",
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
]

PART_TESTS = [name for cases in PARTS for name in cases]

LISTENER_TESTS = ["TestHoldStopsAListenersLeaseAndOneListenerDeliversAfterTheRelease"]

TAGS = [
    "external",
    "no-sandbox",
    "requires-network",
]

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

def _subtest_pattern(test, subtest):
    """The pattern that takes test's subtest alone: each level anchored, each $ written $$, since
    Bazel expands make variables in a test's args."""
    return "/".join(["^%s$$" % _literal(level) for level in [test] + subtest.split("/")])

SKIP = shell.quote("|".join([anchored(PART_TESTS + LISTENER_TESTS)] + [
    _subtest_pattern(test, subtest)
    for test, _, subtests in SUBTESTS
    for subtest in subtests
]))

def _selections():
    selections = {}
    for index, cases in enumerate(PARTS):
        selections["writerhold_part_%d_test" % (index + 1)] = (["-test.run", anchored(cases)], cases)
    for test, prefix, subtests in SUBTESTS:
        for subtest in subtests:
            selections["%s_%s_test" % (prefix, _slug(subtest))] = (
                ["-test.run", shell.quote(_subtest_pattern(test, subtest))],
                [test, "%s/%s" % (test, subtest.replace(" ", "_"))],
            )
    return selections

_SELECTIONS = _selections()

RUNS = {name: args for name, (args, _) in _SELECTIONS.items()}

REQUIRED = {name: cases for name, (_, cases) in _SELECTIONS.items()}

def writerhold_test_parts():
    """Declare each part of RUNS as a shared part of writerhold_test, written before it in the
    package, and the part that runs LISTENER_TESTS, with the check that each passes the cases that it
    names, and writerhold_test's check."""
    selected_cases_check(
        name = "writerhold_parts_check",
        cases = dict(REQUIRED, writerhold_listener_test = LISTENER_TESTS),
        refuse_skips = True,
    )
    required_cases_check(
        name = "writerhold_rest_check",
        refuse_skips = True,
        selected = True,
    )
    for name, args in RUNS.items():
        go_test_part(
            name = name,
            of = "writerhold_test",
            args = args,
            check = ":writerhold_parts_check",
            shared = True,
        )
    go_test_part(
        name = "writerhold_listener_test",
        of = "writerhold_test",
        args = ["-test.run", anchored(LISTENER_TESTS)],
        check = ":writerhold_parts_check",
        data = ["//packages/envoy/cmd/listener"],
        env = {"ENVOY_TEST_BINARIES": json.encode([{
            "command": "envoy-listener",
            "binaries": [{
                "flags": [],
                "path": "$(rlocationpath //packages/envoy/cmd/listener)",
            }],
        }])},
        shared = True,
        # A processor for the two listener processes.
        tags = TAGS + ["cpu:2"],
    )
