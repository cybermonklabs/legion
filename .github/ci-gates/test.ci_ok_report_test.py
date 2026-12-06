# The ci_ok_report_test filter's gate: what job test reads.
GATE = harness("ci_ok_report_test", "Test ci-ok's report and the check-run post (a stand-in gh)",
        f"{SCRIPTS}/ci-ok-report.test.sh", [
    (f"{SCRIPTS}/ci-ok-report.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok-hold.sh", "the ci-ok job's hold step, the other script under test"),
    (".github/actions/ci-ok-replace/action.yml", "the structural cases read the replacement action's token "
                                               "and hold-age settings"),
    (f"{SCRIPTS}/post-check-run.sh", "`.github/scripts/ci-ok-report.sh#$script_dir/post-check-run.sh` posts with it, and "
                                     "`.github/scripts/ci-ok-report.test.sh#post-check-run.sh called with no marker` and `.github/scripts/ci-ok-report.test.sh#post-check-run.sh posts the marker it was given` "
                                     "runs it on its own"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/ci-ok-report.sh#$script_dir/gh-read.sh` and `.github/scripts/ci-ok-hold.sh#$script_dir/gh-read.sh` source it for their bounded reads"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/ci-ok-report.sh#$script_dir/workflow_paths.py` reads the router's API leaf name, and "
                                     "ci-ok-replace.sh the router's names for its inventory"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it for the verdict's lost-runner reading, and "
     "ci-ok-replace.sh sources it to class a lost changes or producer, for which no early ci-ok is posted"),
    (f"{SCRIPTS}/ci-ok-replace.sh",
     "`.github/scripts/ci-ok-report.sh#$script_dir/ci-ok-replace.sh` sources its helpers for its own job's limit, cancel moment, "
     "run time and definition and whether its failed step waits for the upstream producer, and runs its classify mode for "
     "changes and for the upstream producer"),
    (f"{SCRIPTS}/ci-ok-replace-work.sh",
     "`.github/scripts/ci-ok-replace.sh#ci-ok-replace-work.sh` sources it when ci-ok-report.sh sources ci-ok-replace.sh: "
     "its functions load beside the classifier's"),
    ("tests/ci/ci-ok-replace/**",
     "ci-ok-report.test.sh serves the captured job records, annotations and logs of the outside-cancel and lost-runner "
     "cases from it"),
    (".github/workflows/*.yaml",
     "ci-ok-replace.sh reads the limits and definitions of the jobs the report cases name off ci.yaml and each file it calls, "
     "and the consumer cases copy them into a tree whose tool-fallback job has a wait step"),
    (f"{SCRIPTS}/ci-ok.sh", "`.github/scripts/ci-ok-report.sh#verdict` reaches its verdict with it, and ci-ok-report.test.sh's "
                            "verdict helper runs it for the group behind the front of the queue"),
    (f"{SCRIPTS}/ci-ok.jq", "ci-ok.sh's program includes it, and `.github/scripts/ci-ok-report.sh#program` includes it for `ended`, "
                            "a caller's result from its jobs, and for `of_job`, which its lost-runner jobs filter reads too"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "`.github/scripts/ci-ok-report.sh#$script_dir/ci-ok-classes.sh` reads the classes "
                                    "through it, and the harness's class cases run it"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci-ok-classes.sh runs it"),
])
