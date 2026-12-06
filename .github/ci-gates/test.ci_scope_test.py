# The ci_scope_test filter's gate: what job test reads.
GATE = harness("ci_scope_test", "Test the dispatch selector and the pull request's runs (a stand-in GitHub)",
               f"{SCRIPTS}/ci-scope.test.sh", [
    (f"{SCRIPTS}/ci-scope.sh", "the script under test, which every case runs in a fixture root as the scope step runs it"),
    (f"{SCRIPTS}/workflow_paths.py", "the selector and same-head reader share the extracted router's location and exact leaf identity"),
    ("tests/ci/ci-ok-replace/**", "the replacement harness reads canonical captured jobs, annotations, logs and base-capture artifacts"),
    (f"{SCRIPTS}/ci-ok-replace.sh", "ci-replacement.sh runs its classify mode for each job of the replaced run's work"),
    (f"{SCRIPTS}/ci-ok-replace-work.sh", "ci-ok-replace.sh sources it"),
    (f"{SCRIPTS}/runner-shutdown.sh", "ci-ok-replace.sh sources it for the lost-runner forms it classes"),
    (f"{SCRIPTS}/ci-job-graph.jq", "the job graph ci-scope.sh reads the flags, the step gates, a request's closure "
                                   "and its refusal from, whose functions the harness holds"),
    (f"{SCRIPTS}/gh-read.sh", "ci-scope.sh sources it for its reads of the pull requests"),
    (f"{SCRIPTS}/ci-ok-classes.sh", "a negative copy of the selector reads the tested outputs through it, and the "
                                    "harness links it into each fixture root"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "ci-ok-classes.sh runs it"),
    (".github/wait-in-place-producers.yaml", "every case places it in its fixture root, and each closure the harness "
                                             "walks reads it"),
    (f"{SCRIPTS}/testdata/ci-scope/**", "the stand-in gh put first on PATH, the pulls API answers it serves and the "
                                        "fixture jobs the cases add to a copy of ci.yaml"),
    (f"{SCRIPTS}/ci-pull-request-runs.sh", "ci-scope.sh hands a pull request's run to its same-head mode, and the "
                                           "step's second harness tests both its modes"),
    (f"{SCRIPTS}/ci-pull-request-runs.test.sh", "the step's second harness, which sources test-lib.sh too"),
    (f"{SCRIPTS}/testdata/ci-pull-request-runs/**", "the event payloads and the runs, jobs, compare and cancel "
                                                    "answers both harnesses serve"),
    (f"{SCRIPTS}/testdata/ci-replacement/**", "the stand-in gh the second and third harnesses put first on PATH, "
                                               "which hands every other call to the first's, the stand-in "
                                               "classifier and the replaced run's answers the third serves"),
    (f"{SCRIPTS}/ci-scope-outputs.sh", "ci-scope.sh and ci-replacement.sh write their outputs and refusals with it"),
    (f"{SCRIPTS}/ci-replacement.sh", "ci-scope.sh hands a dispatch that names replaces-run or attempt to it, and the "
                                     "step's third harness tests it"),
    (f"{SCRIPTS}/ci-replacement.test.sh", "the step's third harness, which sources test-lib.sh too"),
    (f"{SCRIPTS}/ci-replacement-component-cases.sh", "the selector harness sources its explicitly synthetic component cases"),
    (f"{SCRIPTS}/ci-replacement-component.test.py", "the component cases run the shared evaluator against independently expected full work and bases"),
    (f"{SCRIPTS}/ci-replacement-writer-cases.sh", "the selector harness sources its real producer/capture/writer-to-selector cases"),
    (f"{SCRIPTS}/ci-replacement-record.test-helper.sh", "produces the unchanged real writer records the selector cases read"),
    (f"{SCRIPTS}/ci-ok-replace-capture-cases.sh", "the record helper runs INFRA-7845's producer rows unchanged and keeps each row's record"),
    (f"{SCRIPTS}/ci-ok-replace-work-test-lib.sh", "the real writer helper reuses WK5's canonical rig"),
    (f"{SCRIPTS}/changes-outputs.sh", "the real writer helper writes successful router outputs through it"),
    (f"{SCRIPTS}/ci-ok.jq", "ci-ok-replace-work.sh sources it via _replace_work_jqr"),
    (f"{SCRIPTS}/ci_router_outputs.py", "the component tests reuse its evaluator, caller-step reader and step-limit reporting"),
    (f"{SCRIPTS}/ci_ok_classes.py", "the shared evaluator imports its class reading"),
    (f"{SCRIPTS}/edited-migrations-base.sh", "explicit-none recovery reuses the group's canonical base rule"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the base resolver fetches the group head and one main snapshot through it"),
    (".github/workflows/*.yaml", "component full-work, step-gate and base consumers read the actual caller and called workflows"),
])
