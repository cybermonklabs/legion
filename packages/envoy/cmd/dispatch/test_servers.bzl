"""dispatch_test_servers: the builds of the server that tests start, with the stamps and the build
tag BUILD.bazel's ENVOY_TEST_BINARIES (_TEST_BINARIES) declares them under."""

load("//bazel/go:defs.bzl", "go_binary")

# The stamped builds of envoy-dispatch that the tests of dispatch_test and of the targets that take
# its environment ask cmdtest for (cmdtest.BuildStamped): by each go_binary's name, the command name
# the tests ask with and the commit they stamp, natsDownCommit (nats_unreachable_test.go,
# native_receipts_test.go), groupCancelCommit (merge_group_cancel_harness_test.go), fleetBuildC1
# and fleetBuildC2 (multiprocess_test.go), factsReleaseC1 and factsReleaseC2
# (legion_facts_build_multiprocess_test.go), and the non-commit stamp decisions-build-b
# (step_boot_test.go).
STAMPED = {
    "dispatch_test_c1": ("envoy-dispatch-c1", "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"),
    "dispatch_test_c2": ("envoy-dispatch-c2", "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"),
    "dispatch_test_decisions_b": ("envoy-dispatch-decisions-b", "decisions-build-b"),
    "dispatch_test_facts_c1": ("envoy-dispatch-facts-c1", "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"),
    "dispatch_test_facts_c2": ("envoy-dispatch-facts-c2", "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"),
    "dispatch_test_merge_group_cancel": ("envoy-dispatch-merge-group-cancel", "6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c"),
    "dispatch_test_nats_down": ("envoy-dispatch-nats-down", "5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"),
}

# The build tag of every server build the tests start, the tag serverTag (main_test.go) gives
# cmdtest: the go_binary rules of dispatch_test_servers build with it, and _TEST_BINARIES declares
# them under its flag, so both name one tag.
SERVER_TAG = "testhooks"

def dispatch_test_servers():
    """The builds of the server that tests start.

    dispatch_test_plain, unstamped, for the tests of this module and of the daemon, the browser and
    stack bundles (//packages/envoy) and pi-legion's rows, and the stamped build of each name of
    STAMPED. Each is built with testhooks, the build that holds the test hooks and the
    DISPATCH_TEST_* settings those tests set; :dispatch, the production build, has no tag.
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
