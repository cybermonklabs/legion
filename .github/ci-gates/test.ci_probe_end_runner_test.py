# The ci_probe_end_runner_test filter's gate: what job test reads.
GATE = harness("ci_probe_end_runner_test", "Test the probe that ends its runner (a stand-in gh)",
        f"{SCRIPTS}/ci-probe-end-runner.test.sh", [
    (f"{SCRIPTS}/ci-probe-end-runner.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "the script sources it: each read goes through gh_read's ladder, whose three attempts the refused cases count"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/contents-ci-probe-f3f6e061.answer",
     "the stand-in gh answers each read of a file the case serves none of with it: GitHub's 404 for .github/ci-probe at f3f6e061"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/contents-ci-tools-yaml-f3f6e061.txt",
     "the cases serve its bytes as .github/ci-probe, a file that exists, with the probe line and without it"),
])
