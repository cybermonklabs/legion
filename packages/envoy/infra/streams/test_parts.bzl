"""The parts of //packages/envoy/infra/streams:streams_test that run their tests apart.

Each part runs its tests on streams_test's race binary, and streams_test skips every part's tests
and runs the rest. The tests were dealt by their measured run times, so that each part stays
within its 60 s deadline.
"""

load("//bazel/go:defs.bzl", "anchored", "go_test_part")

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
    """Declares the parts, after streams_test."""
    for name, cases in _PARTS.items():
        go_test_part(
            name = name,
            of = "streams_test",
            args = [
                "-test.run",
                anchored(cases),
            ],
            shared = True,
        )
