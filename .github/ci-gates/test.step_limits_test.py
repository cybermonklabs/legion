# The step_limits_test filter's gate: what job test reads.
GATE = harness("step_limits_test", "Test the step limits inventory and reading", f"{SCRIPTS}/step-limits.test.sh", [
    (f"{SCRIPTS}/step-limits.py", "the harness runs the argparse CLI for every subcommand"),
    (f"{SCRIPTS}/step_limits_inventory.py", "the CLI and harness import its static inventories and checks"),
    (f"{SCRIPTS}/step_limits_read.py", "the CLI and harness import its Actions reader and cache writers"),
    (f"{SCRIPTS}/step_limits_sizing.py", "the CLI and harness import its timing join, limit arithmetic and TSV readers"),
    (f"{SCRIPTS}/step_limits_bounds.py", "the inventory and sizing modules read its BOUNDS entries and sizers"),
    (f"{SCRIPTS}/step_limits_yaml.py", "the inventory, bounds, reading and sizing modules share its YAML helpers"),
    (f"{SCRIPTS}/workflow_paths.py", "the modules import the shared script-reach rule and YAML helpers from it"),
    (f"{SCRIPTS}/ci_images.py", "step_limits_bounds.py imports the image manifest reader to count each registry read"),
    (f"{SCRIPTS}/testdata/step-limits/**", "the fixture read, matrix-leg, pairs and ci-images cases, the c49a397a controls "
                                          "and the reading's captured runs"),
    (".github/workflows/**", "the 'real list exits 0' check inventories every workflow. The head fetches cases also "
                             "read workflows, and the 'pairs exits 0 at the head' check runs pairs over them"),
    (".github/actions/**", "the 'real list exits 0' check follows each local action a workflow uses. The head fetches "
                           "cases read the actions and their reached scripts"),
    (".github/e2e-scripts.json", "the 'real list exits 0' check expands e2e.yaml's dynamic matrix from this file's "
                                 "hosted rows"),
    (".github/ci-tools.yaml", "the fetch bounds use each row's second_source and max_time, including every ghcr-mirror "
                              "row mirror-ci-tools.sh may fill"),
    (".github/ci-images.yaml", "step_limits_bounds.py reads its rows to count the registry reads of the ci-images steps, "
                               "which the 'real list exits 0' check sizes"),
    ("packages/envoy/docker/Dockerfile", "step_limits_bounds.py reads its FROM lines to count the pull windows of the "
                                         "envoy-smoke pull step, which the 'real list exits 0' check reaches"),
    (f"{SCRIPTS}/ci-tools-proof.sh", "the ladder cases read STAGED_ROWS to size the stage bound. The 'real list exits 0' "
                                    "check follows this script from workflow steps"),
    (f"{SCRIPTS}/check-ci-images.sh", "the 'real list exits 0' check reads the Python program this script runs. "
                                      "The head fetches cases classify its registry-read lines"),
    (f"{SCRIPTS}/release-push.sh", "the 'real list exits 0' check follows this script from workflow steps. "
                                  "The head fetches cases classify its network-client lines"),
    (f"{SCRIPTS}/url-fetch.sh", "release-push.sh and dispatch-browser-fetch-artifact.sh source it. The 'real list exits 0' "
                                "check and the head fetches cases read its curl lines, which "
                                "`.github/scripts/step_limits_inventory.py#FETCH_EXPLICIT_TABLE` maps"),
    (f"{SCRIPTS}/check-pr-text.sh", "the 'real list exits 0' check follows this script from workflow steps and "
                                   "classifies its git reads through gh_read"),
])
