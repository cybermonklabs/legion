"""The machinery of a ci.yaml run: its routes, the targets job's selection and the leg inventory
it writes, the change base and fetches, the Go and Bun records a leg keeps, the log guard every
step's network commands run under, the writer of a step's own workflow commands and the helper
that writes its file commands.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_run_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

def ci_run_targets():
    """Declares the targets."""
    # Job test-arm64: ci-graph.sh, the build graph a leg makes for the tests that read it, over
    # scratch repositories and a stand-in Bazel: the tree record and the sorted rules, the same
    # bytes and digests from one tree, --env's three lines and what moves the tree digest, a GIT_DIR
    # of another repository, empty and partial graphs, query and write failures, and usage errors.
    harness_test(
        name = "ci_graph_test",
        src = "ci-graph.test.sh",
        data = [
            "ci-graph.sh",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )

    harness_test(
        name = "daily_report_test",
        src = "daily-report.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "daily-report.sh",
            "test-lib.sh",
            "//tools:bazelci_testdata_leg",
            "//tools/bazelci/cmd/bazel-cache",
        ],
        env = {"DAILY_REPORT_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"},
    )
    # Job test-arm64: the CI run reading (ci_run_reading.py) as a command, over a stand-in gh and a
    # stand-in Bazel: a run's jobs, runner-minutes, queue entry and Bazel test targets read from its
    # logs; two runs of one tree, and the refusal to call two trees' overlap reruns; UNKNOWN, never
    # 0, for a log GitHub holds no more, refuses, cuts or counts otherwise; and the external-test
    # query's block. The reading runs the pinned copy of ci-reading.py version 23 that ci-test-results
    # embeds, checked against its sha256.
    harness_test(
        name = "ci_run_reading_test",
        src = "//bazel/sh:python-unittest.sh",
        args = [
            ".github/scripts",
            "ci_run_reading_test",
        ],
        data = [
            "ci_run_reading.py",
            "ci_run_reading_test.py",
            "//tools/bazelci/cmd/ci-test-results:pinned/ci-reading-v23.py",
        ],
    )

    # The reader of a run's leg inventory that coverage-list --from-bep reads: the started jobs'
    # legs on each route, what each leg owes, a manifest from before `started`, and each refusal,
    # over manifests written as the targets job writes them.
    harness_test(
        name = "leg_selection_test",
        src = "leg_selection.test.sh",
        data = ["leg_selection.py"],
    )

    # Job test-arm64: the check that a leg's Postgres service allows the connections a Dispatch
    # test lane needs, the number Bazel's build of the connections program prints.
    harness_test(
        name = "pg_connection_ceiling_test",
        src = "pg-connection-ceiling.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "pg-connection-ceiling.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the e2e proof selector. Cases read this repository's proof list and the proofs
    # under scripts/e2e.
    harness_test(
        name = "select_e2e_proofs_test",
        src = "select-e2e-proofs.test.sh",
        data = [
            "ci-log-command",
            "ci_log_command.py",
            "select-e2e-proofs.sh",
            "test-lib.sh",
            "//:.github/e2e-scripts.json",
            "//scripts:e2e_proofs",
        ],
    )

    # Job test-arm64: the Postgres service settings and their read-back.
    harness_test(
        name = "postgres_service_settings_test",
        src = "postgres-service-settings.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "ci-log-parse.py",
            "postgres-service-settings.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: go_build_tags.py's cross-platform tag sets, and the vet commands that
    # //bazel/go:defs.bzl's go_vet_darwin and go_code_rules_vet run for each set.
    harness_test(
        name = "go_build_tags_test",
        src = "go-build-tags.test.sh",
        data = [
            "go-vet-tool.sh",
            "go_build_tags.py",
            "test-lib.sh",
            "//bazel/go:defs.bzl",
        ],
    )

    # Job test-arm64: go_name_lists.py over wrapped Go targets, with a stand-in Bazel that answers
    # its one query from a fixture graph: each wrapper read as its inner under its own label, rules
    # 1 to 5 through wrappers (the plugin-pack part among them, and parts of other builds and run
    # shapes for rule 5), a wrapper whose args name its inner in no $(rootpath), a test name only a
    # block comment and a raw string write, a test after a string's escaped backslash and a rune's
    # escaped quote, and a failed query. go_build_tags.py lists the fixture's test files with the
    # go on PATH.
    harness_test(
        name = "go_name_lists_test",
        src = "go-name-lists.test.sh",
        data = [
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )

    # Job test-arm64: the edited-migrations check's choice of base (fixture git remotes; no
    # GitHub), in checkouts the history step (fetch-main-history.sh) made whole, and its refusal of
    # a shallow one.
    harness_test(
        name = "edited_migrations_base_test",
        src = "edited-migrations-base.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the one fetch of history every CI job that reads history makes, HEAD's and
    # main's history and the release tags without their files (a fixture git remote; pkill and
    # pgrep stand-ins).
    harness_test(
        name = "fetch_main_history_test",
        src = "fetch-main-history.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the wrapper and the reader of the bun test reports. It runs the Bun on PATH
    # over test files of its own.
    harness_test(
        name = "bun_test_reports_test",
        src = "bun_test_reports.test.sh",
        data = [
            "bun_test_record.py",
            "bun_test_reports.py",
            "bun_test_run.py",
            "ci-log-command",
            "ci_log_command.py",
            "test-lib.sh",
            "//:.bun-version",
        ],
    )

    # Job test-arm64: the machine watch. It starts the watch in a user, mount and PID namespace of
    # its own (unshare, setpriv) and mounts tmpfs there, which the sandbox's own namespaces refuse;
    # the job lets unprivileged user namespaces first (sudo sysctl). Under GITHUB_ACTIONS a refused
    # namespace fails the harness rather than skipping it: no-sandbox. It reads only its data, from
    # harness.sh's copy, the kernel's own readings and host programs whose bytes CI keys
    # (LEGION_RUNNER_TOOLS), and no network, so its result is cached (cacheable).
    harness_test(
        name = "disk_watch_test",
        src = "disk_watch.test.sh",
        data = [
            "disk_watch.py",
            "test-lib.sh",
        ],
        cacheable = True,
        tags = [
            "no-sandbox",
            "requires-userns",
        ],
    )

    # Job test-arm64: the build cache prune of the cache fills. It builds a scratch module with the
    # host go, under a GOCACHE and GOMODCACHE of its own. Its real-go cases hold the marking of the
    # Go the job installs from the daemon's go.mod, and the cache fills' prunes rest on the Go of
    # Envoy's go.mod too.
    harness_test(
        name = "go_cache_working_set_test",
        src = "go-cache-working-set.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "go-cache-working-set.sh",
            "test-lib.sh",
            "//packages/daemon:go.mod",
            "//packages/envoy:go.mod",
        ],
    )

    # Retained expression/matrix reader regressions and real ci.yaml concurrency, scope, and
    # comparison/MIGRATION_BASE handoff checks (running edited-migrations-base.sh over a fixture git
    # remote). Its verdict-name case reads the merge bot's verdict names (ready.go),
    # merge-bot-check's staging verdict and the merge bot runtime stand-in's job list. It reads
    # ci.yaml with the declared PyYAML.
    tool_harness_test(
        name = "workflow_expressions_test",
        src = "workflow-expressions.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "workflow_expressions.py",
            "//:.github/workflows/ci.yaml",
            "//packages/envoy/cmd/dispatch:testdata/merge-bot-runtime/jobs.json",
            "//packages/envoy/cmd/merge-bot-check:staging.go",
            "//packages/envoy/internal/dispatch/mergebot:ready.go",
        ],
        tools = ["pyyaml"],
    )

    # ci.yaml's routes: ci-route.sh's one case per route and per refusal, each run through the
    # script and through each job condition of ci.yaml with the shared evaluator, the broken copies
    # that must disagree, ci-ok's verdict over fixtures of its needs, the jobs each route starts
    # with each test job at its most legs (targets.py's JOBS), the steps an empty leg runs, every
    # step and composite-action step a merge group runs that the merge bot's staging push runs too,
    # each step that push runs, the runner's own included, placed as setup (mergebot's
    # stagingSetupSteps) or as work, and the gate's outputs, from gate.sh over the stand-in GitHub,
    # through ci.yaml's wiring. It reads the workflows with the declared PyYAML.
    tool_harness_test(
        name = "ci_route_test",
        src = "ci-route.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "ci-ok-judge.sh",
            "ci-route.sh",
            "ci-targets/cancel-runs.sh",
            "ci-targets/fake-gh.py",
            "ci-targets/gate.py",
            "ci-targets/gate.sh",
            "ci-targets/pr-state.sh",
            "ci-targets/targets.py",
            "ci_log_command.py",
            "gh-read.sh",
            "workflow_expressions.py",
            "//.github/actions:tree",
            "//:github_workflows",
            "//packages/envoy/internal/dispatch/mergebot:staging_recovery.go",
        ],
        tools = ["pyyaml"],
    )

    # The targets job's selection: each route's population, the classes, the slow,
    # merge-group-placement, merge-group-excluded and graph-audit exclusions, the
    # release population, the bootstrap's dealt partition and the times table's packed one, each
    # leg's flags and time limit, the manifest and the browser rows it writes, and bazel-diff's
    # invocation, over a fixture graph a fake `bazel query` answers and a fake bazel-diff over a
    # scratch git repository; and that --config=ci keeps going after a failure, over .bazelrc and
    # setup-bazel's home rc.
    harness_test(
        name = "ci_targets_test",
        src = "ci-targets/targets.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci_log_command.py",
            "ci-log-guard.sh",
            "ci-targets/impacted.sh",
            "ci-targets/targets.py",
            "//:.bazelrc",
            "//.github/actions/setup-bazel:home_rc",
        ],
    )

    # Job test-arm64: ci-log-guard.sh under bash and dash, over a stand-in client that plants each
    # workflow command form on both streams, read in the runner's four stream orders; and each
    # inline copy of the guard that a workflow or action step defines, found with the declared
    # PyYAML in every workflow and action file, driven the same way, each npm publish step whole,
    # its own workflow commands through the writer beside the guard (ci-log-command).
    tool_harness_test(
        name = "ci_log_guard_test",
        src = "ci-log-guard.test.sh",
        data = [
            "ci-log-command",
            "ci-log-guard.sh",
            "ci-log-parse.py",
            "test-lib.sh",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: the step writer, ci-log-command, run alone and through ci-log-command.sh: its
    # frame and escaping, the cut at the one write's limit, the plain command with no token file,
    # and its refusal of a bad token, sink or writer; and each run-step template of
    # ci-log-templates.txt: the writer it embeds is ci-log-command, a planted workflow command on
    # either stream stays inert in each of the runner's read orders (ci-log-parse.py), and each
    # failure of its prelude stops the step before its script runs.
    harness_test(
        name = "ci_log_command_test",
        src = "ci-log-command.test.sh",
        data = [
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-command.test.py",
            "ci-log-parse.py",
            "ci-log-templates.txt",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: ci_log_command.py's emit: the plain command on standard error with no token
    # file, the framed command on the sink with one, and its refusal of a missing or failed writer.
    harness_test(
        name = "ci_log_command_python_test",
        src = "//bazel/sh:python-unittest.sh",
        args = [
            ".github/scripts",
            "ci_log_command_test",
        ],
        data = [
            "ci-log-command",
            "ci_log_command.py",
            "ci_log_command_test.py",
        ],
    )

    # Job test-arm64: real file-command step bodies, with planted values and
    # helper-removed controls, decoded with the runner's env/PATH file rules.
    tool_harness_test(
        name = "ci_file_command_test",
        src = "ci-file-command.test.sh",
        data = [
            "ci-file-command.sh",
            "ci-file-command.test.py",
            "ci-log-command",
            "ci-log-command.sh",
            "ci-log-guard.sh",
            "ci-log-templates.txt",
            "ci-tools-proof.sh",
            "dispatch-e2e-prepare.sh",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )
