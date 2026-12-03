# The Go CPU record's reader runs over captured runs, jobs, logs and artifacts served by a
# stand-in gh, and scans the live Envoy import graph in addition to fixture modules.
GATE = gate("go_cpu_record", GO_CPU_RECORD_JOB, reads=reads(
    (f"{SCRIPTS}/go_cpu_record.test.sh", at(GO_CPU_RECORD_JOB, GO_CPU_RECORD_STEP, workflow=CI)),
    (TEST_LIB, "go_cpu_record.test.sh sources it for check/is/summary"),
    (f"{SCRIPTS}/go_cpu_record.py", "the script under test"),
    (f"{SCRIPTS}/go-cpu-runner.py", "the row classes and the row reader go_cpu_record.py loads from it"),
    (f"{SCRIPTS}/go_build_tags.py", "the script imports go_skips_dir from it, the one copy of which directories go passes over"),
    (f"{SCRIPTS}/testdata/go-cpu/**", "the harness's fixtures: the runs, the jobs pages, the log excerpts and the artifacts its stand-in gh serves"),
    (".github/workflows/ci-job-envoy-go.yaml", "case R0 compares the reader's job names with the Postgres jobs and their aggregator declared in this workflow"),
    (f"{ENVOY}/**/go.mod", "the reader uses go.mod for its import path and skips nested modules"),
    (f"{ENVOY}/**/*.go", "roundtrips and factors follow test imports through the live Envoy module's Go sources"),
) + CI_SELF, workflow=CI)
