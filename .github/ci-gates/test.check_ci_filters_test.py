# The check_ci_filters_test filter's gate: what job test reads.
GATE = harness("check_ci_filters_test", "Test the CI filter check", f"{SCRIPTS}/check-ci-filters.test.sh", [
    (f"{SCRIPTS}/check-ci-filters.sh", "the script under test, symlinked into every fixture (check-ci-filters.test.sh's fixture function)"),
    (f"{SCRIPTS}/ci_filter_coverage.py", "the engine the fixtures link in beside it"),
    (f"{SCRIPTS}/audited_scripts.py", "the readings of the scripts a step runs, which the engine's TAG_RUNS rule reads a step through, linked in beside it"),
    (f"{SCRIPTS}/ci_workflow_rules.py", "the rules the fixtures link in beside it"),
    (f"{SCRIPTS}/ci_report_rule.py", "the report rule the fixtures link in beside it"),
    (f"{SCRIPTS}/workflow_paths.py", "the path model the fixtures link in beside it"),
    (f"{SCRIPTS}/go_build_tags.py", "the build-tag reader rule 20 imports, linked in beside it"),
    (f"{SCRIPTS}/ci_job_reads.py", "check-ci-filters.test.sh's derived function imports this table to derive the plain step's -run lists"),
    (f"{SCRIPTS}/ci_filter_sources.py", "the loader of the gate files and //ci: lines the fixtures link in beside it"),
    (f"{SCRIPTS}/ci_ok_classes.py", "the reader of ci-ok's classes the fixtures link in beside the engine"),
    (f"{SCRIPTS}/ci-ok-classes.jq", "the program the fixtures link in, which rule 7's cases run over each fixture's "
                                    "ci.yaml"),
    (f"{SCRIPTS}/go_legs.py", "ci_job_reads.py imports it, and its import reads .github/go-legs.yaml"),
    (f"{SCRIPTS}/bun_test_record.py", "ci_job_reads.py imports the bun test wrapper's path and its upload action from it"),
    (".github/go-legs.yaml", "the import of ci_job_reads.py reads the daemon's legs from it"),
    (f"{SCRIPTS}/ci-filters-generate.sh", "the changes job's wrapper the fixtures link in, which the fail-open and "
                                          "base-tree cases run"),
    (f"{SCRIPTS}/fetch-depth-if-shallow.sh", "the fixtures link it in beside ci-filters-generate.sh, which fetches a "
                                             "base it lacks through it in the base-fetch cases"),
    (f"{SCRIPTS}/ci_ts_listing.py", "the TypeScript listing the fixtures link in, which the generate mode imports"),
    (f"{SCRIPTS}/ci-reads-convert", "the converter cases load it and run its gate and filter steps"),
    (f"{SCRIPTS}/ci_table_merge.py", "the converter's table step strips the old tables and merges the table through it"),
    (f"{SCRIPTS}/ci_ts_programs.py", "the converter's filters step imports it for each filter's listed trees"),
    (".github/ci-gates/*.py", "the derived function's import of ci_job_reads.py loads every gate file"),
    ("tests/models/reads.txt", "the formal-models gate reads the generated input list"),
    ("tests/models/manifest.json", "the formal-models gate reads the manifest"),
    (".github/workflows/ci-job-formal-models.yaml", "the fuzz-cache case runs the model selection step"),
    (".github/workflows/ci-results.yaml", "the runner-refusal case runs the run: text of go-checks' step checks and of "
                                          "the select steps of formal-models and formal-models-select, and the "
                                          "deep-join case that of formal-models' step tests, each taken from this file, "
                                          "with formal-models-select's fuzz prefix and formal-models-legs' corpus-save key"),
    # The deep-join case builds a reader of the joined report with go build -overlay: a package main
    # the overlay adds under internal/dispatch/specgraph of the envoy module, which imports that
    # package. What the build reads of this repository is specgraph's closure in the module, the
    # files that closure embeds, and the envoy module's own workspace, which picks every version.
    *((path, f"the deep-join case's reader imports {ENVOY}/internal/dispatch/specgraph, and its go build "
             "compiles this non-test file of that package's closure in the envoy module (envoy_import_closure)")
      for directory in envoy_import_closure(f"{ENVOY}/internal/dispatch/specgraph")
      for path in files_but_tests(directory)),
    (f"{ENVOY}/internal/dispatch/specgraph/schema/spec-node.schema.json",
     "the deep-join case's reader build embeds it: specgraph's //go:embed in read.go"),
    (f"{ENVOY}/internal/dispatch/text/dashboard-pages.json",
     "the deep-join case's reader build embeds it: a //go:embed of internal/dispatch/text, in specgraph's closure"),
    (f"{ENVOY}/go.mod", "the deep-join case builds its reader in the envoy module, whose requirements pick each "
                        "version of specgraph's dependencies"),
    (f"{ENVOY}/go.sum", "the deep-join case's reader build checks each module of specgraph's closure against it"),
    (f"{ENVOY}/go.work", "the deep-join case's reader build runs in packages/envoy, so go reads the envoy module's "
                         "own workspace"),
    (f"{ENVOY}/go.work.sum", "the deep-join case's reader build checks a module of that workspace no go.sum holds "
                             "against it"),
    (".github/workflows/ci-job-typecheck.yaml", "check-ci-filters.test.sh runs its darwin vet step's own run text "
                                                "over a module with a negated tag"),
    (FORCED_ORDER, "check-ci-filters.test.sh reads its go flags, which must pass -tags odatrace, the one name "
                   "beyond the toolchain's that go_build_tags.py leaves out of every vet"),
])
