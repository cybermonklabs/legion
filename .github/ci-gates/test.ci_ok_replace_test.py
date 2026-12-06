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
    (f"{SCRIPTS}/ci-ok-replace-work.sh",
     "`.github/scripts/ci-ok-replace.sh#ci-ok-replace-work.sh` sources it, so the classify mode the cases run and the "
     "inventories load it"),
])
