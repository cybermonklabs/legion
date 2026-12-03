# The ci_ok_test filter's gate: what job test reads.
GATE = harness("ci_ok_test", "Test ci-ok's verdict", f"{SCRIPTS}/ci-ok.test.sh", [
    (f"{SCRIPTS}/ci-ok.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok.jq", "`.github/scripts/ci-ok.sh#program` and `.github/scripts/ci-ok.sh#rows` runs its program with `jq -L \"$script_dir\"` and `include \"ci-ok\"`"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it, and the harness drives it with a stand-in gh: it is what reads "
     "a failure the platform caused off this run's check runs"),
    *ci_retry("runner-shutdown.sh sources it from its own directory for the retry its gh reads go through"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/runner-shutdown.sh#pwd)/gh-read.sh` sources it from its own directory for "
                              "the wait for a rate limit its composed reads run through"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "`.github/scripts/ci-ok.test.sh#ci-ok-classes.sh` reads ci-ok's classes off ci.yaml through it "
     "for the cases of the jobs split into legs"),
    (f"{SCRIPTS}/lane-verdicts.py", "ci-ok.sh runs it from its own directory with --queue-off on a pull request's run, for the "
                                    "held-back suites no merge group runs, which its held-back cases' not-run lines name"),
    (f"{SCRIPTS}/ci_router_outputs.py", "lane-verdicts.py imports it for the evaluator its --queue-off reading of ci.yaml's "
                                        "outputs runs through"),
    (f"{SCRIPTS}/ci_ok_classes.py", "lane-verdicts.py and ci_router_outputs.py import it for the classes the held-back "
                                    "outputs are read with"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci_ok_classes.py runs it over ci.yaml's jobs, and "
                                    "`.github/scripts/ci-ok-classes.sh#ci-ok-classes.jq` is the program ci-ok-classes.sh runs"),
    (".github/workflows/*.yaml",
     "`.github/scripts/ci-ok.test.sh#gate_facts` reads ci.yaml and the file each caller of a job split into legs calls, and "
     "lane-verdicts.py --queue-off reads ci.yaml's changes outputs for the held-back suites no merge group runs"),
])
