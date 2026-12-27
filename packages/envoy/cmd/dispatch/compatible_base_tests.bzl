"""dispatch_compatible_base_tests: the targets of the tests in twobuild_compatible_*_test.go, which
run this tree beside the build before it, an older session host or the rows of the release after it.

Each test has a target of its own, so that a Verification check names one label, a test holds only
the builds it reads, and a skip fails the target that owns it (dispatch_build_test's test).
dispatch_twobuild_previous_test and dispatch_twobuild_same_test, which run every other test of the
tag and pass over a skip, leave these out (COMPATIBLE_BASE_TESTS).

A new target may run for 60 seconds at most, start-up of its servers included
(bazel/size_ratchet.py), and testwait gives up at about 41. So a test of many cases runs in parts,
each with a rig of its own. The target with the test's own name runs every case that `parts` does not
name, so a case added to the test runs with no edit here. To cut a test that is too slow, move case
numbers into another list of its `parts`.
"""

load("@dispatch_build_pins//:pins.bzl", "PINS")
load("//bazel/sh:defs.bzl", "harness_test")
load("//packages/envoy/cmd/listener:short_waits.bzl", "SHORT_WAIT_BUILDS")
load("//packages/envoy/scripts:defs.bzl", "dispatch_build_test")

_PREDECESSOR = {"DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD": "//packages/envoy/scripts:dispatch_compatible_base_predecessor_release"}

_OLDER_HOST = {"ENVOY_OLDER_HOST_BUILD": "//packages/envoy/scripts:older_comment_host"}

_PINS = {
    "DISPATCH_COMPATIBLE_BASE_PREDECESSOR_BUILD": "COMPATIBLE_BASE_PREDECESSOR_COMMIT",
    "ENVOY_OLDER_HOST_BUILD": "OLDER_HOST_COMMIT",
}

_PREDECESSOR_BROKER = {"DISPATCH_PREVIOUS_BROKER_BUILD": "//packages/envoy/scripts:dispatch_compatible_base_predecessor_broker"}

_LISTENERS = struct(
    # listenertest finds the listener's directory from .bazelversion, also when the listener is declared.
    data = ["//:bazel_pins"] + ["//packages/envoy/cmd/listener:" + name for name in SHORT_WAIT_BUILDS],
    prebuilt = {
        "binaries": [
            {
                "flags": [
                    "-ldflags",
                    " ".join(["-X %s=%s" % (key, value) for key, value in defs]),
                ],
                "path": "$(rlocationpath //packages/envoy/cmd/listener:%s)" % name,
            }
            for name, defs in SHORT_WAIT_BUILDS.items()
        ],
        "command": "envoy-listener",
    },
)

_FLOOR_CENSUS = struct(
    data = ["//packages/envoy/cmd/envoy-floor-census"],
    prebuilt = {
        "binaries": [{
            "flags": [],
            "path": "$(rlocationpath //packages/envoy/cmd/envoy-floor-census)",
        }],
        "command": "envoy-floor-census",
    },
)

_FLOORS = {
    "dispatch_compatible_build_floor": dict(
        test = "TestTwoBuildsRecordRaiseAndAnswerTheirBuildFloors",
        builds = _PREDECESSOR,
    ),
    "dispatch_compatible_floor_census": dict(
        test = "TestTheFloorCensusReadsATwoServerHubUnderThePreviousCallout",
        builds = _PREDECESSOR_BROKER,
        programs = [_FLOOR_CENSUS],
    ),
    "dispatch_compatible_listener_floor": dict(
        test = "TestDispatchProbesTheListenerFloorAcrossTheCalloutsRelease",
        builds = _PREDECESSOR_BROKER,
        declare = {"DISPATCH_CURRENT_BROKER": "//packages/envoy/cmd/cipherd:cipherd"},
    ),
}

_FORM_COPIES = {
    "dispatch_form_copies_answer": dict(
        test = "TestFormCopiesOfAnAnswerWhileBtwHasNoSession",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_card": dict(
        test = "TestFormCopiesOfABtwShownAsACard",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_claimant": dict(
        test = "TestFormCopiesBesideTheClaimantsCopy",
        builds = _OLDER_HOST,
        parts = [["FC03", "FC07"]],
    ),
    "dispatch_form_copies_keep_expiry": dict(
        test = "TestFormCopiesPastAKeepsTime",
        # Each of its 12 cases waits out a keep of 15 seconds, and the binary's own 8 at a time
        # would wait it out twice.
        args = ["-test.parallel=12"],
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_message_route": dict(
        test = "TestFormCopiesOfARetryThroughTheMessageRoute",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_moved": dict(
        test = "TestFormCopiesInAMovedThread",
        builds = _OLDER_HOST,
        parts = [["FC39", "FC40", "FC41", "FC42"]],
    ),
    "dispatch_form_copies_one_mode": dict(
        test = "TestFormCopiesOfARetryInOneMode",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_predecessor": dict(
        test = "TestFormCopiesBesideTheBuildBeforeTheBase",
        builds = _PREDECESSOR | _OLDER_HOST,
    ),
    "dispatch_form_copies_processes": dict(
        test = "TestFormCopiesAcrossTwoProcesses",
        builds = _OLDER_HOST,
        # Its first two levels are the direction of the change of process and the half before or
        # after it, and each case needs both halves in one run.
        case_level = 3,
        parts = [["FC15"]],
    ),
    "dispatch_form_copies_restart": dict(
        test = "TestFormCopiesAcrossARestart",
        builds = _OLDER_HOST,
        parts = [["FC19", "FC20"]],
    ),
    "dispatch_form_copies_retried_card": dict(
        test = "TestFormCopiesOfABtwRetriedBeforeItsReport",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_role": dict(
        test = "TestFormCopiesThroughARole",
        builds = _OLDER_HOST,
        parts = [["FC10", "FC18", "FC35"]],
    ),
    "dispatch_form_copies_second_listener": dict(
        test = "TestFormCopiesThroughASecondListener",
        builds = _OLDER_HOST,
    ),
    "dispatch_form_copies_send": dict(
        test = "TestFormCopiesOfASendAndItsRetry",
        builds = _OLDER_HOST,
        parts = [["FC05", "FC05b", "FC05c", "FC05d", "FC05e"]],
    ),
}

_POST_KEYS = {
    "dispatch_post_keys_addresses": dict(test = "TestPostKeysAddresses"),
    "dispatch_post_keys_answers": dict(test = "TestPostKeysAnswers"),
    "dispatch_post_keys_comments": dict(test = "TestPostKeysOfComments"),
    "dispatch_post_keys_drain": dict(test = "TestPostKeysDrainBeforeTheArm"),
    "dispatch_post_keys_history": dict(test = "TestPostKeysHistory"),
    "dispatch_post_keys_message_form": dict(test = "TestPostKeysOfMessageFormPosts"),
    "dispatch_post_keys_messages": dict(test = "TestPostKeysOfMessages"),
    "dispatch_post_keys_predecessor": dict(
        test = "TestPostKeysBesideTheBuildBeforeTheBase",
        builds = _PREDECESSOR,
    ),
    "dispatch_post_keys_release1_retries": dict(test = "TestPostKeysOfRetriesBesideRelease1"),
}

_WITHHELD = {
    "dispatch_withheld_answers": dict(test = "TestWithheldReportsLeaveCardsAndAnswersAsTheyStand"),
    "dispatch_withheld_btw": dict(test = "TestWithheldBtwIsNamedOnTheClaimantsCopy"),
    "dispatch_withheld_changed_hands": dict(test = "TestWithheldFrameThatChangedHands"),
    "dispatch_withheld_direct_posts": dict(test = "TestPrivateRulePassesDirectPostsToTheirOwnSession"),
    "dispatch_withheld_no_route": dict(
        test = "TestWithheldFrameWhoseReportFindsNoRoute",
        builds = _PREDECESSOR,
    ),
    "dispatch_withheld_refused_report": dict(test = "TestWithheldReportThatDispatchDoesNotTake"),
    "dispatch_withheld_send": dict(test = "TestWithheldSendReadsNotDelivered"),
}

_TARGETS = _FLOORS | {
    name: target | {"programs": [_LISTENERS]}
    for name, target in (_FORM_COPIES | _POST_KEYS | _WITHHELD).items()
}

COMPATIBLE_BASE_TESTS = sorted([target["test"] for target in _TARGETS.values()])

def _test_targets(name, test, commit, server, server_data, inner, builds = {}, declare = {}, programs = [], args = [], case_level = 1, parts = []):
    named = [case for part in parts for case in part]
    if len({case: None for case in named}) != len(named):
        fail("%s: a case is in two of its parts: %s" % (name, ", ".join(named)))
    env = {
        "DISPATCH_CURRENT_COMMIT": commit,
        "DISPATCH_TEST_LAZY_TEMPLATES": "1",
        "ENVOY_TEST_BINARIES": json.encode([server] + [program.prebuilt for program in programs]),
    } | {_PINS[variable]: PINS[_PINS[variable]] for variable in builds if variable in _PINS}
    for index, part in enumerate([[]] + parts):
        dispatch_build_test(
            name = name + ("_part_%d" % (index + 1) if index else "") + "_test",
            size = "small",
            timeout = "short",
            args = args,
            builds = builds,
            but_cases = [] if index else named,
            case_level = case_level,
            cases = part,
            data = server_data + [label for program in programs for label in program.data],
            deadline = 60,
            declare = declare,
            env = env,
            inner = inner,
            services = ["postgres"],
            tags = [
                "cpu:2",
                "resources:memory:2700",
                "x86_64",
            ],
            test = test,
            tools = [
                "bun",
                "jq",
            ],
        )

def dispatch_compatible_base_tests(commit, server, server_data, inner):
    """A target for each part of each test, and one that holds the table to the test files.

    Args:
      commit: the commit that this tree's stamped server carries.
      server: ENVOY_TEST_BINARIES' entry for envoy-dispatch, plain and stamped with commit.
      server_data: the labels server names.
      inner: the package's tests compiled with the tag twobuild, a go_tagged_inner written before.
    """
    for name, target in _TARGETS.items():
        _test_targets(
            name = name,
            commit = commit,
            inner = inner,
            server = server,
            server_data = server_data,
            **target
        )
    harness_test(
        name = "dispatch_compatible_base_targets_test",
        size = "small",
        timeout = "short",
        src = "compatible-base-targets.test.sh",
        args = [",".join(COMPATIBLE_BASE_TESTS)],
        data = native.glob(["twobuild_compatible_*_test.go"]),
    )
