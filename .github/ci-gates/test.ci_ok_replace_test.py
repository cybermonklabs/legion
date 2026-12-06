# The ci_ok_replace_test filter's gate: what job test reads.
GATE = harness("ci_ok_replace_test", "Test the class of an ended job (a stand-in gh)",
        f"{SCRIPTS}/ci-ok-replace.test.sh", [
    (f"{SCRIPTS}/ci-ok-replace.sh", "the script under test: the harness runs its classify mode, and sources it for the inventories of the workflow files"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok-replace.sh#$replace_dir/runner-shutdown.sh` sources it: it reads each job's annotations and log, "
     "a lost runner's three forms, and cuts a log into steps"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/runner-shutdown.sh#pwd)/gh-read.sh` sources it: each read goes through gh_read's ladder, whose three attempts the refused cases count"),
    (f"{SCRIPTS}/testdata/ci-ok-replace/**",
     "the captured job records, annotations, logs and jobs lists the cases serve through the stand-in gh"),
    (".github/workflows/*.yaml",
     "the script reads ci.yaml and each file it calls for each job's names, limit, needs and steps, and the inventories hold them"),
    (f"{SCRIPTS}/dispatch-browser-verdict.sh", "the inventory of the merge job's error lines reads its ::error:: texts"),
    (f"{SCRIPTS}/dispatch-browser-reading-rows.sh", "the inventory of the merge job's error lines reads its ::error:: texts"),
    (f"{SCRIPTS}/dispatch-browser-merge-reports.sh", "the inventory of the merge job's error lines reads its ::error:: texts"),
    (f"{SCRIPTS}/ci-ok-replace-work.test.sh",
     "`.github/scripts/ci-ok-replace.test.sh#ci-ok-replace-work.test.sh` sources it: the cases of the verdict and wait modes, "
     "their record and their replacement runs"),
    (f"{SCRIPTS}/ci-ok-replace-work-test-lib.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-work-test-lib.sh` sources it: the stand-in gh, git, clock "
     "and sleep, the declared tree and the helpers those cases share"),
    (f"{SCRIPTS}/ci-ok-replace-browser-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-browser-cases.sh` sources it: the cases of dispatch-browser's "
     "shards, dashboard and merge job"),
    (f"{SCRIPTS}/ci-ok-replace-consumer-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-consumer-cases.sh` sources it: the cases of a producer, "
     "its consumers and a folded work"),
    (f"{SCRIPTS}/ci-ok-replace-matrix-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-matrix-cases.sh` sources it: the cases of matrix instances, "
     "lost legs and the image builds"),
    (f"{SCRIPTS}/ci-ok-replace-work.sh",
     "`.github/scripts/ci-ok-replace.sh#ci-ok-replace-work.sh` sources it: the verdict and wait modes those cases run"),
    (f"{SCRIPTS}/ci-ok.jq",
     "`.github/scripts/ci-ok-replace-work.sh#_replace_work_jqr` runs each program of the verdict with it on jq's path: "
     "a caller's result from its jobs and whether changes selected a job"),
    (f"{SCRIPTS}/ci-ok-classes.sh",
     "`.github/scripts/ci-ok-replace-work.sh#ci-ok-classes.sh` reads ci-ok's classes for what a replaced changes selects"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "`.github/scripts/ci-ok-classes.sh#ci-ok-classes.jq` is the program it runs"),
    (f"{SCRIPTS}/changes-outputs.sh",
     "`.github/scripts/ci-ok-replace-work-test-lib.sh#changes-outputs.sh` writes the outputs of each changes the cases serve, "
     "and `.github/scripts/ci-ok-replace-work.test.sh#changes-outputs.sh`'s own case holds what it writes"),
    (f"{SCRIPTS}/gh-read-stand-in.py",
     "`.github/scripts/ci-ok-replace-work.test.sh#gh-read-stand-in.py` is the stand-in GitHub the real gh dispatches to for a 5xx "
     "and a dropped answer"),
])
