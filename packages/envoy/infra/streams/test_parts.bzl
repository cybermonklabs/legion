"""The parts of //packages/envoy/infra/streams:streams_test that run their tests apart.

Each part runs its tests on streams_test's race binary, and streams_test skips every part's tests
and runs the rest. The tests were dealt by their measured run times, so that each part stays
within its 60 s deadline. Each part's check, streams_parts_check, requires each test it names to
pass, so a test a part names that the binary no longer runs fails that part. That check and
streams_test's own, streams_rest_check, fail a run that skips any test or subtest.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")
load("//bazel/go:required_cases.bzl", "required_cases_check", "selected_cases_check")

_PARTS = {
    "streams_check_test": ["TestStreamsCheckChangesNothing"],
    "streams_measure_stream_test": ["TestStreamsUpdateMakesAndRaisesTheMeasureStream"],
    "streams_replicas_test": ["TestStreamsUpdateChangesOnlyReplicas"],
    "streams_unknown_test": [
        "TestStreamsCensusThatCannotListIsUnknown",
        "TestStreamsUpdateIsUnknownWhenAWriteDrawsNoAnswer",
    ],
}

PART_TESTS = [case for cases in _PARTS.values() for case in cases]

def streams_test_parts():
    """Declares the parts, after streams_test, with their check, and streams_test's check."""
    selected_cases_check(
        name = "streams_parts_check",
        cases = _PARTS,
        refuse_skips = True,
    )
    required_cases_check(
        name = "streams_rest_check",
        refuse_skips = True,
        selected = True,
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
