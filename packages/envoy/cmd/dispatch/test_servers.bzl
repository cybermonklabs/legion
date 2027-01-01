"""dispatch_test_servers: the builds of the server that tests start, with the stamps, the build
settings and the build tag BUILD.bazel's ENVOY_TEST_BINARIES (_TEST_BINARIES) declares them under."""

load("//bazel/go:defs.bzl", "go_binary")

STAMPED = {
    "dispatch_test_c1": ("envoy-dispatch-c1", "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"),
    "dispatch_test_c2": ("envoy-dispatch-c2", "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"),
    "dispatch_test_decisions_b": ("envoy-dispatch-decisions-b", "decisions-build-b"),
    "dispatch_test_facts_c1": ("envoy-dispatch-facts-c1", "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"),
    "dispatch_test_facts_c2": ("envoy-dispatch-facts-c2", "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"),
    "dispatch_test_merge_group_cancel": ("envoy-dispatch-merge-group-cancel", "6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c"),
    "dispatch_test_nats_down": ("envoy-dispatch-nats-down", "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"),
    "dispatch_test_worker_alone": ("envoy-dispatch-worker-alone", "a10ea10ea10ea10ea10ea10ea10ea10ea10ea10e"),
}

LINE_SERVERS = {
    "dispatch_test_event_lines": ("envoy-dispatch-event-lines", {
        "main.eventMarkIntervalBuild": "2s",
        "main.headWriteMaxDeliveriesBuild": "2",
        "main.headWriteRedeliverAfterBuild": "10ms",
        "main.githubRateFirstAfterBuild": "1s",
    }),
    "dispatch_test_failed_serve_lines": ("envoy-dispatch-failed-serve-lines", {
        "main.eventMarkIntervalBuild": "100ms",
        "main.holdLinesBuild": "on",
        "main.serveFailureBuild": "on",
    }),
    "dispatch_test_held_lines": ("envoy-dispatch-held-lines", {
        "main.eventMarkIntervalBuild": "100ms",
        "main.holdLinesBuild": "on",
        "main.stopGraceBuild": "6s",
    }),
    "dispatch_test_held_stop_lines": ("envoy-dispatch-held-stop-lines", {
        "main.eventMarkIntervalBuild": "100ms",
        "main.holdLinesBuild": "on",
        "main.serveFailureBuild": "on",
        "main.holdStopBuild": "on",
    }),
    "dispatch_test_serve_failure": ("envoy-dispatch-serve-failure", {
        "main.serveFailureBuild": "on",
    }),
    "dispatch_test_sooner_kill_lines": ("envoy-dispatch-sooner-kill-lines", {
        "main.eventMarkIntervalBuild": "100ms",
        "main.holdLinesBuild": "on",
        "main.stopGraceBuild": "2s",
        "main.serveFailureBuild": "on",
    }),
}

# The production build, linked with a value for each test setting that a test build refuses.
PRODUCTION_SERVER = ("dispatch_test_production", "envoy-dispatch-production", {
    "main.%s" % setting: "unread"
    for setting in [
        "eventMarkIntervalBuild",
        "githubRateFirstAfterBuild",
        "headWriteMaxDeliveriesBuild",
        "headWriteRedeliverAfterBuild",
        "holdLinesBuild",
        "holdStopBuild",
        "serveFailureBuild",
        "stopGraceBuild",
    ]
})

SERVER_TAG = "testhooks"

def dispatch_test_servers():
    """The builds of the server that tests start.

    dispatch_test_plain, unstamped, for the tests of this module and of the daemon, the browser and
    stack bundles (//packages/envoy) and pi-legion's rows, the stamped build of each name of
    STAMPED, and the build of each name of LINE_SERVERS, whose settings its event line tests need.
    Each is built with testhooks, the build that holds the test hooks and the
    DISPATCH_TEST_* settings those tests set; :dispatch, the production build, has no tag, and
    neither has PRODUCTION_SERVER's, which a test starts to see that it reads no test setting.
    """
    go_binary(
        name = "dispatch_test_plain",
        basename = "dispatch",
        embed = [":dispatch_lib"],
        gotags = [SERVER_TAG],
        race = "off",
        visibility = [
            "//packages/daemon/internal/daemon:__pkg__",
            "//packages/daemon/internal/intake:__pkg__",
            "//packages/daemon/internal/testbuild:__pkg__",
            "//packages/envoy:__pkg__",
            "//packages/envoy/internal/dispatch/api:__subpackages__",
            "//packages/envoy/internal/dispatch/app:__pkg__",
            "//packages/pi-legion:__pkg__",
            "//scripts:__pkg__",
        ],
    )
    for name, stamp in STAMPED.items():
        go_binary(
            name = name,
            embed = [":dispatch_lib"],
            gotags = [SERVER_TAG],
            race = "off",
            visibility = ["//packages/envoy:__pkg__"],
            x_defs = {"main.buildCommit": stamp[1]},
        )
    for name, (_, settings) in LINE_SERVERS.items():
        go_binary(
            name = name,
            embed = [":dispatch_lib"],
            gotags = [SERVER_TAG],
            race = "off",
            x_defs = settings,
        )
    name, _, settings = PRODUCTION_SERVER
    go_binary(
        name = name,
        embed = [":dispatch_lib"],
        race = "off",
        x_defs = settings,
    )
