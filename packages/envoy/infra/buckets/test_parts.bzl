"""The parts of //packages/envoy/infra/buckets:buckets_test that run their tests apart.

Each part runs its tests on buckets_test's binary, and buckets_test skips every part's tests and
runs the rest in its three shards. A hold part runs one test, which starts the writer hold's whole
stack (writerhold/holdtest): a broker over a test Postgres, a cluster of nats-servers and the
clustered hub's Kubernetes objects. The other parts' tests were dealt by their measured run times,
so that each part stays within its 60 s deadline. Each part's check, buckets_parts_check, requires
each test it names to pass, so a test a part names that the binary no longer runs fails that part.
That check and buckets_test's own, buckets_rest_check, fail a run that skips any test or subtest.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "required_cases_check", "selected_cases_check")

_PARTS = {
    "buckets_commands_test": [
        "TestAFlagItsWordDoesNotReadIsRefused",
        "TestARestoresStartIsSortedByTheErrorsType",
        "TestCreateLeavesABucketThatIsThereAsItIs",
        "TestCreateMakesAMissingBucketAsAListenersUser",
        "TestCreateMakesAMissingBucketWithAnotherClientConnected",
        "TestCreateMakesTheMissingBucketsAtTheFirstUp",
        "TestCreateRefusesAPlatformToken",
        "TestRecreateChecksTheManifestBytesItHashed",
        "TestTheUsageNamesEveryFlag",
    ],
    "buckets_restore_delete_test": [
        "TestARestoresUnansweredDeleteOfAStreamStillThereIsUnknown",
        "TestARestoresUnansweredDeleteThatLandedReadsTheStreamGone",
        "TestTheRestoresDeleteWaitsPastFiveSecondsForItsAnswer",
    ],
}

_HOLD_PARTS = {
    "buckets_hold_create_test": ["TestCreateUnderAHoldMakesNoBucket"],
    "buckets_hold_interrupted_restore_test": ["TestHoldPreflightAnInterruptedRestore"],
    "buckets_hold_jsm_test": ["TestHoldBackupAndRestoreThroughJsm"],
    "buckets_hold_other_archive_test": ["TestRestoreRefusesAnotherStreamsArchiveBeforeDeletingTheBucket"],
    "buckets_hold_recreate_backup_test": ["TestHoldRecreateDeletesOnlyWhatItsBackupCovered"],
    "buckets_hold_recreate_placement_test": ["TestHoldARecreateJetStreamCannotPlaceIsMadeOncePlacementIsPossible"],
    "buckets_hold_recreate_signed_test": ["TestHoldRecreateTakesItsCoverageFromTheSignedBackup"],
    "buckets_hold_renamed_binary_test": ["TestHoldBypassRenamedBinary"],
    "buckets_hold_restore_cut_once_test": ["TestHoldARestoreCutOnceCompletesOnItsRerun"],
    "buckets_hold_restore_cut_twice_test": ["TestHoldARestoreCutTwiceStopsNamingBothRuns"],
    "buckets_hold_restore_placement_test": ["TestHoldARestoreJetStreamNeverPlacesStopsAtOneLimit"],
    "buckets_hold_restore_stop_aborted_test": ["TestHoldARestoreStoppedWithItsBucketDeletedIsAborted"],
    "buckets_hold_stopped_restore_test": ["TestHoldAStoppedRestoreThatChangedNothingReleases"],
    "buckets_hold_unheld_restore_test": ["TestHoldBypassUnheldRestore"],
    "buckets_hold_unlisted_machine_test": ["TestHoldBypassUnlistedMachine"],
    "buckets_hold_writer_after_proof_test": ["TestHoldBypassWriterAfterTheProof"],
}

# external: Bazel reuses no cached result, so each run CI selects proves the hold at its head.
_HOLD_TAGS = [
    "external",
    "no-sandbox",
    "requires-network",
]

PART_TESTS = [case for parts in [_PARTS, _HOLD_PARTS] for cases in parts.values() for case in cases]

REQUIRED = {name: cases for parts in [_PARTS, _HOLD_PARTS] for name, cases in parts.items()}

RUNS = {
    name: [
        "-test.run",
        anchored(cases),
    ]
    for parts in [_PARTS, _HOLD_PARTS]
    for name, cases in parts.items()
}

def buckets_test_parts():
    """Declares the parts, after buckets_test, with their check, and buckets_test's check."""
    selected_cases_check(
        name = "buckets_parts_check",
        cases = REQUIRED,
        refuse_skips = True,
    )
    required_cases_check(
        name = "buckets_rest_check",
        refuse_skips = True,
    )
    for name in _PARTS:
        go_test_part(
            name = name,
            of = "buckets_test",
            args = RUNS[name],
            check = ":buckets_parts_check",
            shared = True,
        )
    for name in _HOLD_PARTS:
        go_test_part(
            name = name,
            of = "buckets_test",
            args = RUNS[name],
            check = ":buckets_parts_check",
            services = ["postgres"],
            shared = True,
            tags = _HOLD_TAGS,
        )
