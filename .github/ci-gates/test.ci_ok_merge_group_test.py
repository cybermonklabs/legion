# The ci_ok_merge_group_test filter's gate: what job test reads. The merge-group verdict's declared
# set, its rule and its wait run over job listings captured from real runs, the wait against a
# stand-in GitHub on a fake clock; it reaches no network.
GATE = harness("ci_ok_merge_group_test", "Test the merge-group verdict's wait (a stand-in GitHub on a fake clock)",
        f"{SCRIPTS}/ci-ok-merge-group.test.sh", [
    (f"{SCRIPTS}/ci-ok-merge-group.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok-judged.jq", "`.github/scripts/ci-ok-merge-group.sh#cmd_judged` runs it: the declared set"),
    (f"{SCRIPTS}/ci-ok-ended.jq", "`.github/scripts/ci-ok-merge-group.sh#cmd_ended` runs it: the rule"),
    (f"{SCRIPTS}/ci-ok-merge-group-stand-in.py",
     "the stand-in GitHub the harness starts, and the as-of transform `.github/scripts/ci-ok-merge-group.test.sh#as_of` runs"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/ci-ok-merge-group.sh#$script_dir/gh-read.sh` sources it for every read of the wait, "
                              "and the harness's NC rows run mutants of a copy of it"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "`.github/scripts/ci-ok-merge-group.sh#wait_inputs` reads ci-ok's classes through it, and "
                                    "`.github/scripts/ci-ok-merge-group.test.sh#run_ci_ok` too"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "`.github/scripts/ci-ok-classes.sh#ci-ok-classes.jq` is the program it runs"),
    (f"{SCRIPTS}/ci-ok.sh", "`.github/scripts/ci-ok-merge-group.test.sh#run_ci_ok` runs it over the NEEDS the script builds"),
    (f"{SCRIPTS}/ci-ok.jq", "ci-ok.sh's program includes it"),
    (f"{SCRIPTS}/runner-shutdown.sh", "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it"),
    (f"{SCRIPTS}/testdata/ci-ok-merge-group/**",
     "the harness's fixtures: the job listings, runs, check-run pages, artifacts and workflow files captured from real runs"),
    (".github/workflows/*.yaml",
     "`.github/scripts/ci-ok-merge-group.test.sh#real` is the directory I1 reads ci.yaml and each file a judged caller calls from"),
])
