# The step_limits_test filter's gate: what job test reads.
GATE = harness("step_limits_test", "Test the step limits inventory and reading", f"{SCRIPTS}/step-limits.test.sh", [
    (f"{SCRIPTS}/step-limits.py", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "step-limits.py imports the shared script-reach rule and YAML helpers from it"),
    (f"{SCRIPTS}/testdata/step-limits/**", "the harness's fixtures: the c49a397a copies and the reading's captured runs"),
    (".github/workflows/**", "the real-tree cases run list, fetches and pairs over every workflow of the repository, and "
                             "the pairs cases change copies of dispatch-browser.yaml"),
    (".github/actions/**", "list follows each local action a workflow uses, and the real-tree cases read the steps of "
                           "install-gotestsum, install-elan, install-model-tools and install-tmux through theirs"),
    (".github/e2e-scripts.json", "list reads e2e.yaml's legs from it, and the case of e2e.yaml's Install tmux reads the "
                                 "legs that install tmux from it"),
    (".github/ci-tools.yaml", "the fetch bounds use each row's second_source and max_time, including every ghcr-mirror "
                              "row mirror-ci-tools.sh may fill"),
    (f"{SCRIPTS}/ci-tools-proof.sh", "the stage bound reads STAGED_ROWS and the real-tree case finds its stage step"),
    (f"{SCRIPTS}/check-ci-images.sh", "a real-tree case finds ci-job-ci-images.yaml's package check in through the "
                                      "program it hands python3"),
    (f"{SCRIPTS}/release-push.sh", "a real-tree case finds release.yaml's step in through it"),
    (f"{SCRIPTS}/url-fetch.sh", "release-push.sh and dispatch-browser-fetch-artifact.sh source it, so the real-tree "
                                "cases read its curl lines, which `.github/scripts/step-limits.py#FETCH_EXPLICIT_TABLE` "
                                "maps"),
    (f"{SCRIPTS}/check-pr-text.sh", "a real-tree case finds pr-title.yaml's step in through its git reads"),
])
