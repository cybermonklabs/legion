# The ci_ok_test filter's gate: what job test reads.
GATE = harness("ci_ok_test", "Test ci-ok's verdict", f"{SCRIPTS}/ci-ok.test.sh", [
    (f"{SCRIPTS}/ci-ok.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok.jq", "`.github/scripts/ci-ok.sh#program` and `.github/scripts/ci-ok.sh#rows` runs its program with `jq -L \"$script_dir\"` and `include \"ci-ok\"`"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it, and the harness drives it with a stand-in gh: it is what reads "
     "a failure the platform caused off this run's check runs"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/runner-shutdown.sh#$_runner_shutdown_dir/gh-read.sh` sources it for its bounded gh reads"),
    (".github/workflows/*.yaml",
     "its restating-steps case reads every workflow for a step named `Pass only when every leg passed`, "
     "which must write the words `.github/scripts/runner-shutdown.sh#RUNNER_SHUTDOWN_RESTATED` holds, and "
     "`.github/scripts/runner-shutdown.sh#CI_OK_WORKFLOW` reads ci.yaml's jobs for the names of each job's check runs"),
])
