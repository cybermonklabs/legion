# The ci_ok_replace_work_test filter's gate: what job test reads.
GATE = harness("ci_ok_replace_work_test", "Test the replacement of a lost job's work (a stand-in gh)",
        f"{SCRIPTS}/ci-ok-replace-work.test.sh", [
    (f"{SCRIPTS}/ci-ok-replace.sh",
     "the script under test: the harness runs its verdict and wait modes, and sources it for the inventories of works and causes"),
    (f"{SCRIPTS}/ci-ok-replace-work.sh",
     "`.github/scripts/ci-ok-replace.sh#ci-ok-replace-work.sh` sources it: the verdict and wait modes the cases run"),
    (f"{SCRIPTS}/workflow_paths.py",
     "`.github/scripts/ci-ok-replace.sh#$replace_dir/workflow_paths.py` reads the router's API leaf names, and changes-outputs.sh its outputs"),
    (f"{SCRIPTS}/runner-shutdown.sh",
     "`.github/scripts/ci-ok-replace.sh#$replace_dir/runner-shutdown.sh` sources it: it reads each job's annotations and log, "
     "a lost runner's three forms, and cuts a log into steps"),
    (f"{SCRIPTS}/gh-read.sh", "`.github/scripts/runner-shutdown.sh#pwd)/gh-read.sh` sources it: each read goes through gh_read's ladder"),
    ("tests/ci/ci-ok-replace/**",
     "the captured job records, annotations, logs, runs, artifacts and dispatch answers the cases serve through the stand-in gh"),
    (".github/workflows/*.yaml",
     "the script reads ci.yaml and each file it calls for each job's names, limit, needs and steps, and the cases' trees copy them"),
    (".github/wait-in-place-producers.yaml", "the work rig copies it beside the workflow tree for producer-consumer closure"),
    (f"{SCRIPTS}/ci-ok-replace-work-test-lib.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-work-test-lib.sh` sources it: the stand-in gh, git, clock "
     "and sleep, the declared tree and the helpers the cases share"),
    (f"{SCRIPTS}/ci-ok-replace-browser-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-browser-cases.sh` sources it: the cases of dispatch-browser's "
     "shards and dashboard"),
    (f"{SCRIPTS}/ci-ok-replace-consumer-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-consumer-cases.sh` sources it: the cases of a producer, "
     "its consumers and a folded work"),
    (f"{SCRIPTS}/ci-ok-replace-matrix-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-matrix-cases.sh` sources it: the cases of matrix instances, "
     "lost legs and the image builds"),
    (f"{SCRIPTS}/ci-ok-replace-capture-cases.sh",
     "`.github/scripts/ci-ok-replace-work.test.sh#ci-ok-replace-capture-cases.sh` sources it: the ordered changes steps, "
     "four losses around the base capture, the recorded cancelled run's base, and invalid listed bases"),
    (f"{SCRIPTS}/ci_router_outputs.py",
     "`.github/scripts/ci-ok-replace-capture-cases.sh#ci_router_outputs` evaluates each changes step's condition "
     "over the outputs of completed preceding steps"),
    (f"{SCRIPTS}/ci_ok_classes.py",
     "`.github/scripts/ci_router_outputs.py#ci_ok_classes` imports the shared reader of ci-ok's classes"),
    (f"{SCRIPTS}/edited-migrations-base.sh",
     "`.github/scripts/ci-ok-replace-capture-cases.sh#wkb_steps` runs the base step's own script "
     "in the case's local merge-group repository"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh",
     "`.github/scripts/edited-migrations-base.sh#fetch-depth-if-shallow.sh` fetches the histories the real base step reads"),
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
