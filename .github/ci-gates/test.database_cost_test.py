# The database_cost_test filter's gate: what job test reads. The reader of database-cost.md runs
# over artifacts captured from run 47304795518 and in the pod, served by a stand-in gh, and over
# the workflows, gates, scripts and test files of this checkout, which it reads at --repo; the step
# runs test_assertions.go's harness too, as the reader's row M5ab, and list_corpus_census.py's, as
# C5d. It reaches no network.
GATE = harness("database_cost_test", "Test the database cost reader", f"{SCRIPTS}/database_cost.test.sh", [
    (f"{SCRIPTS}/database_cost.py", "the script under test"),
    (f"{SCRIPTS}/go_cpu_record.py", "the reader imports its gh, read_log and read_rows from it"),
    (f"{SCRIPTS}/go-cpu-runner.py", "go_cpu_record.py loads the row reader and the row classes from it"),
    (f"{SCRIPTS}/go_build_tags.py", "go_cpu_record.py imports go_skips_dir from it"),
    (f"{SCRIPTS}/test_assertions.go", "the program of row M5ab, which test_assertions.test.sh builds and runs"),
    (f"{SCRIPTS}/test_assertions.test.sh", "row M5ab's harness, which database_cost.test.sh runs"),
    (f"{SCRIPTS}/list_corpus_census.py", "the script of C5d, which list_corpus_census.test.sh runs"),
    (f"{SCRIPTS}/list_corpus_census.test.sh", "C5d's harness, which database_cost.test.sh runs"),
    (f"{SCRIPTS}/testdata/list-corpus-census/**", "C5d's fixtures: the go test events of one list corpus test at the head before C5 and at C5's head"),
    (f"{SCRIPTS}/testdata/database-cost/**", "the fixtures: the artifacts, jobs pages, log and cache restore captures of run 47304795518, the pod's captures, the two attempts of run 47502597145 (packed), B14's exact-hit capture of run 47964434462, the historical trees with their local actions, the span file of a scratch Dispatch's first start, the golden files and test_assertions.go's files"),
    (".github/workflows/*.yaml", "the reader reads ci.yaml's jobs and needs and every workflow a job of it calls: each job's steps, working directories and services"),
    (".github/actions/**/action.y*ml", "the reader reads each local action a workflow step uses, its action.yml or action.yaml (Repo.action), for the cache restores among a composite's steps (restore_steps)"),
    (".github/ci-gates/pi-legion.py", "the reader reads the packages its mode=\"test\" row names"),
    (f"{SCRIPTS}/ci_job_reads.py", "the reader reads the module directory that row names from its constants"),
    (f"{SCRIPTS}/*.sh", "the reader reads each script a workflow step runs for go-test-events, which its SCRIPT_TABLE must hold (M5af)"),
    (f"{SCRIPTS}/*.py", "the same, for the Python scripts a step runs"),
    ("packages/*/scripts/**", "the same, for the scripts of each package"),
    ("packages/pi-legion/scripts/skill-scenarios/rig.test.ts", "the reader reads each batch-scored call, which its RIG_BATCHES must name (M5ag)"),
    ("packages/envoy/internal/dispatch/legionfacts/plans_test.go", "the reader reads the Test functions that call its seed (M5g)"),
    ("packages/envoy/go.mod", "the reader maps a package's directory to its import path through the go.mod above it"),
    ("packages/envoy/infra/go.mod", "the same"),
    ("tools/go.mod", "the same"),
    (f"{DAEMON}/go.mod", "the test job's setup-go installs its Go from it, which test_assertions.test.sh runs; and the reader's module map"),
])
