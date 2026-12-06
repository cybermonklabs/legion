# The reader runs over captured jobs, logs and artifacts served by a stand-in gh, and over
# fixture Go modules. It needs neither the live Envoy sources nor the network.
GATE = harness("go_cpu_record_test", "Test the Go CPU record's reader", f"{SCRIPTS}/go_cpu_record.test.sh", [
    (f"{SCRIPTS}/go_cpu_record.py", "the script under test"),
    (f"{SCRIPTS}/go-cpu-runner.py", "the row classes and the row reader go_cpu_record.py loads from it"),
    (f"{SCRIPTS}/go_build_tags.py", "the script imports go_skips_dir from it, the one copy of which directories go passes over"),
    (f"{SCRIPTS}/ci_filter_sources.py", "the reader projects CPU_REPORT metadata without importing the selection engine"),
    (".github/ci-gates/*.py", "the metadata reader discovers the owner prefixes here, including envoy-go, envoy-go-checks, envoy-go-race and test"),
    (f"{SCRIPTS}/testdata/go-cpu/**", "the harness's fixtures: the runs, the jobs pages, the log excerpts and the artifacts its stand-in gh serves"),
    (".github/workflows/ci-job-envoy-go.yaml", "case R0 checks the reader's Postgres job names and step names against this workflow"),
    (".github/workflows/ci-job-envoy-go-race.yaml", "case R0 checks the reader's forced-order step name against this workflow"),
    (".github/workflows/ci-job-test.yaml", "case R0 checks the reader's pool wait and direct harness steps against this workflow"),
])
