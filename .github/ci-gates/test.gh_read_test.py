# The gh_read_test filter's gate: what job test reads.
GATE = harness("gh_read_test", "Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)",
        f"{SCRIPTS}/gh-read.test.sh", [
    (f"{SCRIPTS}/gh-read.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "the stand-in GitHub gh-read.test.sh starts, which every case calls"),
    (f"{SCRIPTS}/testdata/gh-read/**", "the words the real gh printed, which a stand-in gh prints for the run-list case"),
    (f"{SCRIPTS}/testdata/setup-fetch/**", "the captured crane, buildx and skopeo stderr fixtures gh-read.test.sh replays for registry_read"),
] + [
    (f"{SCRIPTS}/{caller}", "the case of every gh_read caller's class reads each gh_read call of it")
    for caller in ("cancel-started-act.sh", "check-pr-text.sh", "ci-ok-hold.sh", "ci-ok-reconcile.sh",
                   "ci-ok-report.sh", "dispatch-browser-run-reads.sh", "fetch-depth-if-shallow.sh",
                   "large-pr-lanes.sh", "post-check-run.sh", "priority-conflicts.sh", "release-push.sh",
                   "runner-shutdown.sh")
])
