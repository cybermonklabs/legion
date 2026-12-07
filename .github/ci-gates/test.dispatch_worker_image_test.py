# The dispatch_worker_image_test filter's gate: what job test reads.
GATE = harness("dispatch_worker_image_test", "Test the worker-image dispatch (a stand-in gh)",
        f"{SCRIPTS}/dispatch-worker-image.test.sh", [
    (f"{SCRIPTS}/dispatch-worker-image.sh", "the script under test"),
    *ci_retry("dispatch-worker-image.sh sources it from its own directory for the retry its reads of the list, "
              "the run and its jobs go through, and the harness drives that ladder with a stand-in sleep"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it from its own directory: it dispatches through gh_wait_reset "
                              "alone and runs each read's ladder through it, and the harness answers the calls "
                              "those make with a stand-in gh"),
    (f"{SCRIPTS}/testdata/dispatch-worker-image/**", "GitHub's captured answers, which the harness's stand-in gh answers with"),
])
