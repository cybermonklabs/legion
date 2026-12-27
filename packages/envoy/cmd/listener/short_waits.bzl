"""SHORT_WAIT_BUILDS: the listeners that Dispatch's two-build tests start, each with the linker
values it is built with.

A session's unanswered frame comes back after an acknowledgement wait, and a message kept for a
role ends after an hour. A test of 60 seconds can outlast neither at its production length. The
builds (BUILD.bazel) and the flags that cmd/dispatch declares them under
(compatible_base_tests.bzl) both read this table, so no test takes a listener whose waits are not
the ones it asked for.
"""

SHORT_WAIT_BUILDS = {
    "listener_test_short_ack_wait": [
        ("main.sessionAckWaitBuild", "5s"),
    ],
    "listener_test_short_keep": [
        ("main.sessionAckWaitBuild", "5s"),
        ("main.roleKeepWindowBuild", "15s"),
    ],
}
