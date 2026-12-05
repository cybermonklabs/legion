# The daemon-live job: the ten whole-daemon live tests of internal/daemon in DAEMON_LIVE_TESTS,
# which the daemon-go race step skips by name. The job's steps are ci.yaml's own - its checkout,
# the composite action .github/actions/daemon-live, which holds the rest, its first step the
# composite action .github/actions/ci-postgres, which starts its Postgres and reads its settings
# back (ci_job_reads.py's ci_postgres), and its ci-ok report - so the gate names ci.yaml and cites
# each step of an action through the action's file (ci_job_reads.py's action_step). The go test
# runs the ten by name and compiles the package they are in to do it, so this filter is that
# package's whole test closure,
# with what the //ci: lines of its test files declare (the Dispatch server and the listener
# internal/testbuild builds among them), as well as
# what the ten read beyond it: the frozen Bun install, the dispatch CLI they run under bun and the
# modules it loads, scripts/e2e/completion-head.ts and what it loads, and the read script of the
# plan ratings test and the library it sources. Those reads are declared here, keyed on the ten
# names. The reads-check of .github/actions/go-test-events-upload holds each read the trace of the
# package's tests finds to the //ci: lines of its test files and to no gate's
# (ci_filter_coverage.py's package_attribution), so the test files name each such read too:
# handoff_records_live_test.go and plan_ratings_live_test.go their scripts, and
# step_models_live_test.go the Bun install, the CLI and the pi-shared modules. The contracts
# modules the two bun entries load are the listed block .github/scripts/ci_ts_programs.py gives
# this filter, and check-ts-filters.sh holds the filter to every file either entry's bundle loads.
DAEMON_LIVE_CALL = at(DAEMON_LIVE_JOB, "./.github/actions/daemon-live", CI)
DAEMON_LIVE_PULL = at(DAEMON_LIVE_JOB, "Pull the NATS test container image", DAEMON_LIVE_ACTION)
GATE = gate("daemon_live", DAEMON_LIVE_JOB, workflow=CI, runs=[
    script_run(DAEMON_LIVE_ACTION, DAEMON_LIVE_SCRIPT,
               f"its step \"{DAEMON_LIVE_STEP}\", run by {DAEMON_LIVE_CALL}", DAEMON, [f"./{DAEMON_LIVE_PACKAGE}/"]),
], reads=CI_SELF + reads(
    (".github/actions/daemon-live/**", f"{DAEMON_LIVE_CALL} runs the action, which holds the job's other steps"),
    (".github/actions/pull-test-images/**", DAEMON_LIVE_PULL),
    (f"{DAEMON}/internal/testnats/nats.go", f"{DAEMON_LIVE_PULL} const Image"),
    ("packages/envoy-client/bin/dispatch.ts",
     "`packages/daemon/internal/daemon/handoff_records_live_test.go#dispatchCLI` is the dispatch CLI the live tests "
     "run under bun, through `packages/daemon/internal/daemon/handoff_records_live_test.go#cliShell` and, for the "
     "plan ratings read, `packages/daemon/internal/daemon/plan_ratings_live_test.go#personsDispatchPATH`"),
    ("scripts/e2e/completion-head.ts",
     "`packages/daemon/internal/daemon/handoff_records_live_test.go#completionReport` runs it under bun"),
    ("packages/pi-shared/src/handoff-record.ts",
     "`scripts/e2e/completion-head.ts#paneHandoffReport` is imported from it"),
    ("packages/pi-shared/src/git-lock.ts",
     "`packages/pi-shared/src/handoff-record.ts#staleGitLockNote` is imported from it"),
    ("scripts/e2e/plan-ratings-read.sh",
     "`packages/daemon/internal/daemon/plan_ratings_live_test.go#readScript` runs it with bash"),
    ("scripts/e2e/lib/dispatch-read.sh", "`scripts/e2e/plan-ratings-read.sh#lib/dispatch-read.sh` is sourced"),
) + envoy_client_dep("`packages/daemon/internal/daemon/handoff_records_live_test.go#dispatchCLI` is "
                     "packages/envoy-client/bin/dispatch.ts, which imports src/dispatch-cli.ts")
  + bun_job(DAEMON_LIVE_JOB, DAEMON_LIVE_ACTION) + install_jj(DAEMON_LIVE_JOB, DAEMON_LIVE_ACTION)
  + setup_go(DAEMON_LIVE_JOB, f"{DAEMON}/go.mod", DAEMON_LIVE_ACTION)
  + go_test_runner(DAEMON_LIVE_JOB, DAEMON_LIVE_ACTION)
  + ci_postgres(DAEMON_LIVE_JOB, DAEMON_LIVE_ACTION))
