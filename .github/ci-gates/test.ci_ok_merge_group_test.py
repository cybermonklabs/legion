# The ci_ok_merge_group_test filter's gate: what job test reads. The merge-group verdict's declared
# set, its rule and its wait run over job listings captured from real runs, the wait and the job's
# later steps against a stand-in GitHub on a fake clock; it reaches no network.
GATE = harness("ci_ok_merge_group_test", "Test the merge-group verdict's wait (a stand-in GitHub on a fake clock)",
        f"{SCRIPTS}/ci-ok-merge-group.test.sh", [
    (f"{SCRIPTS}/ci-ok-merge-group.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok-judged.jq",
     "a module `.github/scripts/ci-ok-merge-group.sh#cmd_judged` includes, for the called files "
     "(`.github/scripts/ci-ok-judged.jq#called_files`) and the declared set (`.github/scripts/ci-ok-judged.jq#declared_set`)"),
    (f"{SCRIPTS}/ci-ok-ended.jq", "`.github/scripts/ci-ok-merge-group.sh#cmd_ended` runs it: the rule"),
    (f"{SCRIPTS}/ci-ok-replace-lines.jq",
     "the one parse of the replacement script's lines: `.github/scripts/ci-ok-merge-group.sh#replace_states` and "
     "`.github/scripts/ci-ok-ended.jq#ci-ok-replace-lines` include it, and the harness's NC rows copy it beside the rule"),
    (f"{SCRIPTS}/ci-ok-merge-group-stand-in.py",
     "the stand-in GitHub the harness starts, the as-of transform `.github/scripts/ci-ok-merge-group.test.sh#as_of` runs, "
     "and the stand-in of the replacement script that the harness's own ci-ok-replace.sh runs (`replace`)"),
    (f"{SCRIPTS}/gh-read.sh",
     "`.github/scripts/ci-ok-merge-group.sh#$script_dir/gh-read.sh` sources it for every read of the wait and for its clock "
     "and formatters: `.github/scripts/gh-read.sh#gh_read_secs`, `.github/scripts/gh-read.sh#gh_read_now_ms`, "
     "`.github/scripts/gh-read.sh#gh_read_left`, `.github/scripts/gh-read.sh#gh_read_utc` and "
     "`.github/scripts/gh-read.sh#gh_read_header`; `.github/scripts/ci-ok-merge-group.sh#changes_artifact` runs its gh "
     "through `.github/scripts/gh-read.sh#_gh_read_forward`; the harness's NC rows run mutants of a copy of it"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "`.github/scripts/ci-ok-merge-group.sh#wait_inputs` reads ci-ok's classes through it, and "
                                    "`.github/scripts/ci-ok-merge-group.test.sh#run_ci_ok` too"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "`.github/scripts/ci-ok-classes.sh#ci-ok-classes.jq` is the program it runs"),
    (f"{SCRIPTS}/ci-ok.sh", "`.github/scripts/ci-ok-merge-group.sh#cmd_verdict` runs it in the verdict step, and "
                            "`.github/scripts/ci-ok-merge-group.test.sh#run_ci_ok` over the NEEDS the script builds"),
    (f"{SCRIPTS}/ci-ok.jq", "ci-ok.sh's program includes it"),
    (f"{SCRIPTS}/runner-shutdown.sh", "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it: its read of the "
                                      "check runs is the verdict step's one read, which rows R47 and R47b bound"),
    (f"{SCRIPTS}/ci-ok-hold.sh", "`.github/scripts/ci-ok-merge-group.sh#cmd_hold` runs it in the hold step: rows R16b, R28, "
                                 "R28c, R44 and R49 run it on the run's creation the wait kept, against a stand-in git, and "
                                 "the queue's table where the wait kept none, against the stand-in GitHub too; "
                                 "R49b hands the real hold an invalid saved creation, tomorrow, which it rejects before any read"),
    (f"{SCRIPTS}/ci-ok-reconcile.sh", "`.github/scripts/ci-ok-merge-group.sh#cmd_reconcile` runs it in the reconcile step, "
                                      "and an NC row runs a mutant of a copy of it"),
    (f"{SCRIPTS}/ci_router_outputs.py",
     "`.github/scripts/ci-ok-merge-group.test.sh#starts_py` imports its Evaluator, with which R40 and the queue's table read "
     "the if: of each step of ci.yaml's ci-ok-merge-group"),
    (f"{SCRIPTS}/ci_ok_classes.py", "ci_router_outputs.py imports it"),
    (f"{SCRIPTS}/main-bypass-check.sh",
     "the step of main-bypass-check.yaml that R50 runs (`.github/scripts/ci-ok-merge-group.test.sh#bypass_text`) runs it"),
    (f"{SCRIPTS}/testdata/ci-ok-merge-group/**",
     "the harness's fixtures: the job listings, runs, check-run pages, artifacts and workflow files captured from real runs"),
    (".github/workflows/*.yaml",
     "`.github/scripts/ci-ok-merge-group.test.sh#real` is the directory I1 reads ci.yaml and each file a judged caller calls from; "
     "R40 and the queue's table read ci.yaml's ci-ok-merge-group (`.github/scripts/ci-ok-merge-group.test.sh#real_ci`), and R50 "
     "the step of main-bypass-check.yaml it runs"),
])
