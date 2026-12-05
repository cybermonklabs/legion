# The go_test_test filter's gate: what job test reads.
GATE = harness("go_test_test", "Test the Go test runner, its retry and its trace", f"{SCRIPTS}/go-test.test.sh", [
    (f"{SCRIPTS}/go-test-trace.test.sh", "the step's second harness, of the trace and the check of its records"),
    (f"{SCRIPTS}/go-test.sh", "the script under test, which go-test.test.sh copies into its fixture repository"),
    (f"{SCRIPTS}/go-test.jq", "the jsonfile reader go-test.sh includes, copied beside it"),
    (f"{SCRIPTS}/go-test-trace.sh", "the -exec program go-test.sh runs each test binary under, which both harnesses copy"),
    (f"{SCRIPTS}/go-test-trace.bt", "the bpftrace tracer go-test-trace.sh keys on each binary's cgroup, which both harnesses copy"),
    (f"{SCRIPTS}/ci_filter_coverage.py", "its reads-parse and reads-check modes, which both harnesses copy and run"),
    (f"{SCRIPTS}/audited_scripts.py", "`.github/scripts/ci_filter_coverage.py#reading_of` is imported with it, copied beside it"),
    (f"{SCRIPTS}/go_test_steps.py", "`.github/scripts/ci_filter_coverage.py#script_lines` is imported with it, copied beside it"),
    (f"{SCRIPTS}/go_build_tags.py", "`.github/scripts/ci_filter_coverage.py#decode_stream` is imported with it, copied beside it"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/ci_filter_coverage.py#PathsFilter` is imported with it, copied beside it"),
    (f"{SCRIPTS}/go-cpu-exec.py", "GOFLAGS' -exec program, as envoy-go's jobs name it, which go-test.test.sh copies into "
                                  "its fixture repository and runs behind the trace's wrapper"),
    ("packages/envoy/scripts/database-skips.sh", "the skip counter two cases run under the runner, copied into the fixture module"),
    ("packages/envoy/scripts/backend-count.sh", "the store counter two cases run under the runner, copied into the fixture module"),
    (f"{SCRIPTS}/race_memory.py", "the sampler go-test.sh --race-memory runs gotestsum under, copied beside it"),
    (f"{SCRIPTS}/harness-pool.sh", "the pool one case queues its go tests through, run from the repository where it is"),
    (f"{SCRIPTS}/harness_line_times.py", "the stamper harness-pool.sh starts beside each harness it queues"),
    (f"{SCRIPTS}/testdata/go-test/**", "the fixture module every case runs the real go and gotestsum over"),
    (".github/actions/install-gotestsum/**", "the install of the gotestsum the harness runs"),
    (".github/actions/install-bpftrace/**", "the install of the pinned bpftrace the harness's traced cases run under"),
    (".github/ci-tools.yaml", "the gotestsum row that install reads"),
    (f"{SCRIPTS}/ci-tools.sh", "`.github/actions/install-gotestsum/action.yml#$GITHUB_ACTION_PATH/../../scripts/ci-tools.sh` "
                               "sources it: ci_tools_fetch reads the row's sources and checks the digest"),
])
