# The ci_router_outputs_test filter's gate: what job test reads.
GATE = harness("ci_router_outputs_test", "Test the router outputs and the jobs each run starts", f"{SCRIPTS}/ci-router-outputs.test.sh", [
    (f"{SCRIPTS}/ci_router_outputs.py", "the script under test"),
    (".github/workflows/*.yaml", "the concurrency inventory reads every workflow ci.yaml calls, and the probe rows "
                                "read the called test job's steps"),
    (f"{SCRIPTS}/lane-verdicts.py", "the harness runs it over the env ci.yaml's statement step evaluates to and holds its "
                                    "decisions to the outputs"),
    (f"{SCRIPTS}/ci_ok_classes.py", "lane-verdicts.py reads each output's jobs through it, and the harness copies it "
                                    "beside the script"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "the harness reads each gated job's output, and the classes it hands ci-ok.sh, "
                                    "through it"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci_ok_classes.py and ci-ok-classes.sh run it"),
    (f"{SCRIPTS}/ci-scope.sh", "the changes job's scope step, which ci_router_outputs.py runs in its run root on every "
                               "event, so the outputs, the jobs and the run each case reads are the selector's"),
    (f"{SCRIPTS}/ci-job-graph.jq", "ci-scope.sh runs it for the flags, the step gates, a request's closure and its "
                                   "refusal"),
    (f"{SCRIPTS}/gh-read.sh", "ci-scope.sh sources it for its reads of the pull requests, and runner-shutdown.sh for "
                              "its bounded gh reads"),
    (f"{SCRIPTS}/ci-scope-outputs.sh", "ci-scope.sh and ci-replacement.sh write their outputs with it"),
    (f"{SCRIPTS}/ci-replacement.sh", "ci-scope.sh hands it the replacement runs the R2 cases dispatch"),
    (".github/wait-in-place-producers.yaml", "ci_router_outputs.py places it in its run root, and the inventory case "
                                             "walks each closure through it"),
    (f"{SCRIPTS}/testdata/ci-replacement/**", "the stand-in gh ci_router_outputs.py puts first on PATH, the stand-in "
                                              "classifier --classifier links, and the replaced run's answers they serve"),
    ("tests/ci/ci-ok-replace/jobs-46755306161.json", "the browser replacement case reads this canonical captured jobs "
                                                     "array of the run of #6057's group"),
    (f"{SCRIPTS}/testdata/ci-scope/**", "the stand-in gh the first one hands every other call to and the pulls API "
                                        "answers it serves; the harness builds its own fixture jobs"),
    (".github/workflows/ci-job-*.yaml", "--steps, --all-steps and --concurrency read the jobs of the workflow each job of "
                                        "ci.yaml calls, and the inventory reads every step of each"),
    (".github/workflows/browser-image.yaml", "the workflow ci.yaml's browser-image calls, whose build job's concurrency "
                                             "group --concurrency --job reads"),
    (".github/workflows/dispatch-browser.yaml", "the workflow ci.yaml's dispatch-browser calls, whose steps --all-steps "
                                                "reads"),
    (".github/workflows/docs-site.yaml", "the workflow ci.yaml's docs calls, whose steps --all-steps reads"),
    (".github/workflows/worker-image.yaml", "the workflow ci.yaml's worker-image calls, which --all-steps reads beside "
                                            "every other a job of ci.yaml calls"),
    (f"{SCRIPTS}/ci-ok.sh", "the harness runs it over each worker-image row, as ci.yaml's verdict step runs it"),
    (f"{SCRIPTS}/ci-ok.jq", "ci-ok.sh's program includes it"),
    (f"{SCRIPTS}/runner-shutdown.sh", "ci-ok.sh sources it, and the harness answers its read of the check runs "
                                      "with a stand-in gh"),
    (f"{SCRIPTS}/ci-filters-generate.sh", "the harness runs a copy of it to write the fallback file its fall-open "
                                          "cases evaluate the list over"),
    (".github/ci-gates/*.py", "the filter names the script reads (--filters) are the gates' names, which the changes "
                              "job computes the filters this step is handed from (CI_FILTERS_FILE)"),
    (f"{SCRIPTS}/check-ci-filters.sh", "the harness computes the filters with its generate mode when no "
                                       "CI_FILTERS_FILE is given"),
    (f"{SCRIPTS}/ci_filter_coverage.py", "check-ci-filters.sh's engine, which its generate mode runs, and whose "
                                         "GENERATED_HEAD lane-verdicts.py imports to check a computed header"),
    (f"{SCRIPTS}/audited_scripts.py", "the readings of the scripts a step runs, which that engine imports"),
    (f"{SCRIPTS}/ci_job_reads.py", "the engine's data, which loads the gates"),
    (f"{SCRIPTS}/ci_filter_sources.py", "the loader of the gate files and //ci: lines ci_job_reads.py imports"),
    (f"{SCRIPTS}/go_legs.py", "ci_job_reads.py imports it, and its import reads .github/go-legs.yaml"),
    (f"{SCRIPTS}/bun_test_record.py", "ci_job_reads.py imports the bun test wrapper's path and its upload action from it"),
    (".github/go-legs.yaml", "the import of ci_job_reads.py reads the daemon's legs from it"),
    (f"{SCRIPTS}/ci_workflow_rules.py", "the rules check-ci-filters.sh imports"),
    (f"{SCRIPTS}/ci_report_rule.py", "the report rule check-ci-filters.sh imports"),
    (f"{SCRIPTS}/workflow_paths.py", "the path model the engine imports, and PathsFilter matches the probe path "
                                     "and the worker_image filter's verdicts against the generated filters in the harness"),
    (f"{SCRIPTS}/go_build_tags.py", "the build-tag reader the engine imports"),
    (f"{SCRIPTS}/ci_ts_listing.py", "check-ci-filters.sh's generate mode imports it and starts the listings"),
    (f"{SCRIPTS}/ci_ts_programs.py", "ci_ts_listing.start() reads the pairs it lists"),
])
