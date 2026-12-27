"""The parts of //packages/envoy/infra/streams:streams_test that run their tests apart.

Each part runs its tests on streams_test's race binary, and streams_test skips every part's tests
and runs the rest. The tests were dealt by their measured run times, so that each part stays
within its 60 s deadline. Each part's check, streams_parts_check, requires each test it names to
pass, so a test a part names that the binary no longer runs fails that part.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "selected_cases_check")

_PARTS = {
    "streams_census_rule_test": [
        "TestHeldStreamsCensusDeletesOnlyOnALimitsStream",
        "TestTheCensusDeletesAnOSSVFindDurableThatReadsAPrivateFamily",
        "TestTheCensusKeepsTheDurablesOfTheCIRepairAnswers",
        "TestTheCensusLeavesARetiredStreamAlone",
        "TestTheCensusSetsTheNotificationStreamToLimitsFirst",
    ],
    "streams_check_test": ["TestStreamsCheckChangesNothing"],
    "streams_held_negative_ttl_test": ["TestHeldWritesCarryNoNegativeTTL"],
    "streams_lower_drain_refusals_test": [
        "TestStreamsLowerDrainsOnlyThroughTheDeclaredConsumer",
        "TestStreamsLowerEndsAtADrainTheGrantRefuses",
        "TestStreamsLowerRefusesASourceItCannotDrain",
        "TestStreamsLowerStopsAtASourceItDidNotDrain",
    ],
    "streams_lower_drain_test": [
        "TestStreamsLowerCountsNoCopyBelowTheSourcesFloor",
        "TestStreamsLowerDrainsBeforeAMessageSizeLimit",
        "TestStreamsLowerDrainsTheContextSourceBeforeItReads",
        "TestStreamsLowerSaysWhyItDrainedNothing",
    ],
    "streams_lower_test": [
        "TestStreamsLowerCountsAReadingOnlyAtItsBarrier",
        "TestStreamsLowerRefusesALimitBelowWhatIsStored",
        "TestStreamsLowerRefusesAStoreNoReadingHolds",
        "TestStreamsLowerRefusesAnAgeDecrease",
        "TestStreamsLowerRefusesAnOwedMessageSize",
    ],
    "streams_lower_sets_test": [
        "TestStreamsCaptureBarrierAddsOneSubjectBehindTheDenyRead",
        "TestStreamsLowerKeepsEveryOtherSetting",
        "TestStreamsLowerRecordsWhatItSets",
        "TestStreamsLowerSetsAConsumersAckLimit",
        "TestStreamsLowerSetsALimitThatDropsNothing",
    ],
    "streams_missing_test": [
        "TestTheCensusDoesNotRetryAnOfflineStreamOrAnotherFailure",
        "TestTheCensusDoesNotRetryOtherListingsMissingEntries",
        "TestTheCensusListsAgainFromZeroUntilAMissingStreamReturns",
        "TestTheCensusMissingStreamWaitBoundsAnInFlightListing",
        "TestTheCensusMissingStreamWaitChangesNoRetention",
        "TestTheCensusMissingStreamWaitEndsAtThirtySeconds",
        "TestTheCensusMissingStreamWaitEndsOnAnInterrupt",
        "TestTheCensusMissingStreamWaitKeepsAShorterDeadline",
        "TestTheCensusRelistsAfterChangingRetention",
        "TestTheStreamListingKeepsAcceptedAbsencesAndStopsOnTheirFailedProof",
        "TestTheStreamListingStillReturnsMissingImmediately",
    ],
    "streams_measure_stream_test": ["TestStreamsUpdateMakesAndRaisesTheMeasureStream"],
    "streams_replicas_test": ["TestStreamsUpdateStopsAtALimitAboveItsRow"],
    "streams_unknown_test": [
        "TestStreamsCensusThatCannotListIsUnknown",
        "TestStreamsUpdateIsUnknownWhenAWriteDrawsNoAnswer",
    ],
    "streams_update_consumers_test": [
        "TestAnUpdatesOutcomeNamesWhatItRefused",
        "TestHeldStreamsUpdateKeepsAChangedConsumer",
        "TestHeldStreamsUpdateMakesTheDeclaredConsumers",
    ],
    "streams_update_lanes_test": [
        "TestStreamsUpdateCapturesNoLaneAnUndeclaredConsumerReads",
        "TestStreamsUpdateCapturesNoLaneOnAReadThatFails",
        "TestStreamsUpdateCapturesTheLanesOnlyWhenGivenThem",
        "TestStreamsUpdateIsUnknownWhenTheLanesWriteDrawsNoAnswer",
    ],
    "streams_update_retention_test": [
        "TestAReportNamesARetentionChangeWhoseReadBackFails",
        "TestSetRetentionChangesTheRetentionAlone",
        "TestStreamsUpdateKeepsTheRetentionOfARowWhoseConsumerItMayNotMake",
        "TestStreamsUpdateReturnsTheNotificationStreamToLimits",
        "TestStreamsUpdateSetsTheNamedRowsRetention",
    ],
}

PART_TESTS = [case for cases in _PARTS.values() for case in cases]

def streams_test_parts():
    """Declares the parts, after streams_test, with their check."""
    selected_cases_check(
        name = "streams_parts_check",
        cases = _PARTS,
    )
    for name, cases in _PARTS.items():
        go_test_part(
            name = name,
            of = "streams_test",
            args = [
                "-test.run",
                anchored(cases),
            ],
            check = ":streams_parts_check",
            shared = True,
        )
