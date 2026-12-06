# The ci_ok_test filter's gate: what job test reads.
GATE = harness("ci_ok_test", "Test ci-ok's verdict", f"{SCRIPTS}/ci-ok.test.sh", [
    (f"{SCRIPTS}/ci-ok.sh", "the script under test"),
    (f"{SCRIPTS}/ci-ok.jq", "`.github/scripts/ci-ok.sh#program` and `.github/scripts/ci-ok.sh#rows` runs its program with `jq -L \"$script_dir\"` and `include \"ci-ok\"`"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok.sh#$script_dir/runner-shutdown.sh` sources it, and the harness drives it with a stand-in gh: it is what reads "
     "a failure the platform caused off this run's jobs, annotations and logs"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/runner-shutdown.sh#pwd)/gh-read.sh` sources it for its bounded gh reads"),
    (f"{SCRIPTS}/ci-ok-replace-work-test-lib.sh",
     "`.github/scripts/ci-ok.test.sh#unknown_base_producer` sources it in a subshell for the real writer's "
     "recorded jobs, transport stand-ins and artifact helpers"),
    (f"{SCRIPTS}/ci-ok-replace.sh",
     "`.github/scripts/ci-ok-replace-work-test-lib.sh#wk_verdict` runs its real verdict for each unknown base state"),
    (f"{SCRIPTS}/ci-ok-replace-work.sh",
     "`.github/scripts/ci-ok-replace.sh#ci-ok-replace-work.sh` sources the record writer and artifact reader"),
    (f"{SCRIPTS}/workflow_paths.py",
     "`.github/scripts/ci-ok-replace.sh#$replace_dir/workflow_paths.py` reads the router's API leaf names for the "
     "inventory its verdict loads"),
    (f"{SCRIPTS}/changes-outputs.sh",
     "`.github/scripts/ci-ok-replace-work-test-lib.sh#wk_writer` writes the successful changes outputs "
     "whose empty base must refuse replacement"),
    ("tests/ci/ci-ok-replace/**",
     "ci-ok.test.sh reads the captured job records, annotations and logs for the three lost-runner forms"),
    (f"{SCRIPTS}/testdata/ci-replacement/zip-15805860071/merge-group-work.json",
     "the replacement cases read the writer-produced record's matched filters and selection base"),
    (".github/wait-in-place-producers.yaml", "the tool-fallback request case checks the producer edge in this map"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "`.github/scripts/ci-ok.test.sh#ci-ok-classes.sh` reads ci-ok's classes off ci.yaml through it "
     "for the cases of the jobs split into legs"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "`.github/scripts/ci-ok-classes.sh#ci-ok-classes.jq` is the program it runs"),
    (".github/workflows/*.yaml",
     "`.github/scripts/ci-ok.test.sh#gate_facts` reads ci.yaml and the file each caller of a job split into legs calls"),
])
