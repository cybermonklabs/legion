# The dispatch_worker_image_test filter's gate: what job test reads.
GATE = harness("dispatch_worker_image_test", "Test the worker-image dispatch (a stand-in gh)",
        f"{SCRIPTS}/dispatch-worker-image.test.sh", [
    (f"{SCRIPTS}/dispatch-worker-image.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it: it dispatches through gh_wait_reset and reads the run through gh_read, "
                              "and the harness answers the calls those make with a stand-in gh"),
    (f"{SCRIPTS}/testdata/dispatch-worker-image/**", "GitHub's captured answers, which the harness's stand-in gh answers with"),
    (f"{SCRIPTS}/testdata/gh-read/api-401.stderr", "the harness replays a terminal 401 after the step's own dispatch"),
    (f"{SCRIPTS}/testdata/gh-read/api-403.stderr", "the harness replays a terminal permission refusal"),
    (f"{SCRIPTS}/testdata/gh-read/api-404.stderr", "the harness replays terminal metadata/jobs refusals before the queued success answer"),
    (f"{SCRIPTS}/testdata/gh-read/api-410.stderr", "the harness replays a terminal 410 after the step's own dispatch"),
    (f"{SCRIPTS}/testdata/gh-read/api-502.stderr", "the harness replays transient list/run/jobs responses"),
])
