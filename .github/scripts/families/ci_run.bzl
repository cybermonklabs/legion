"""The machinery of a ci.yaml run: its routes, the targets job's selection, the legs and their
evidence, the graph checks, the change base and fetches, and the Go and Bun records a leg keeps.

Also the log guard for a step's network commands, the writer of a step's own workflow commands and
the helper that writes its file commands.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_run_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")
load("//bazel/tools:defs.bzl", "tool_harness_test")

CI_LEG_TEST_DATA = [
    "base-tool.sh",
    "ci-leg.sh",
    "dispatch-browser-runtime-inputs.sh",
    "leg-evidence.sh",
    "leg-failed-targets.sh",
    "test-lib.sh",
    "//packages/dispatch:browser_target_rows_reader",
    "//tools:bazelci_testdata_leg",
    "//tools/bazelci/cmd/bazel-cache",
]

CI_LEG_TEST_ENV = {"CI_LEG_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"}

def ci_run_targets():
    """Declares the targets."""

    # Job test-arm64: the steps of a test job's leg (ci-leg.sh): the validated empty part and each
    # refusal of the targets job's selection by name, the change base in the checkout (a checkout
    # that is shallow, or whose history does not hold base.txt's commit as an ancestor of HEAD,
    # refused by name, and real-git cases in a checkout the history step made), what prepare
    # readies from the part (the Go modules, the listener and held-port image
    # builds, gh_read_test's Runner.Worker case and the contract-order stamp), the frozen
    # runtime.bazelrc, the ordinary run, the daily pair run from nothing and the leg verdict. Stand-in
    # Bazel, Docker, Git and Go, and stand-in gh-read.test.sh and dispatch-e2e-prepare.sh, answer
    # every command of theirs but `bazel-cache verdict`, which CI_LEG_TEST_BAZEL_CACHE makes the
    # real reader, so the FLAKY control is that reader's judgment of the captured flaky shape. The
    # ordinary step's own `run:` text, read from ci.yaml, is signalled as the runner signals it at
    # the step's timeout-minutes.
    tool_harness_test(
        name = "ci_leg_test",
        src = "ci-leg.test.sh",
        data = CI_LEG_TEST_DATA + [
            "fetch-main-history.sh",
            "//:.github/workflows/ci.yaml",
        ],
        tools = ["bun", "pyyaml"],
        env = CI_LEG_TEST_ENV,
    )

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

    # Job test-arm64: the evidence a leg keeps beside a run's BEP (leg-evidence.sh), over the
    # captured cold and flaky shapes, its Go results converted with the Go SDK's test2json.
    harness_test(
        name = "leg_evidence_test",
        src = "leg-evidence.test.sh",
        data = [
            "leg-evidence.sh",
            "test-lib.sh",
            "//bazel/go:test2json",
            "//tools:bazelci_testdata_leg",
        ],
        env = {"LEG_EVIDENCE_TEST_TEST2JSON": "$(rootpath //bazel/go:test2json)"},
    )

    harness_test(
        name = "daily_report_test",
        src = "daily-report.test.sh",
        data = [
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

    # Job test-arm64: the Postgres service settings and their read-back.
    harness_test(
        name = "postgres_service_settings_test",
        src = "postgres-service-settings.test.sh",
        data = [
            "fetch-main-history.sh",
            "postgres-service-settings.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the check that a leg's Postgres service allows the connections a Dispatch
    # test lane needs, the number Bazel's build of the connections program prints.
    harness_test(
        name = "pg_connection_ceiling_test",
        src = "pg-connection-ceiling.test.sh",
        data = [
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
            "select-e2e-proofs.sh",
            "test-lib.sh",
            "//:.github/e2e-scripts.json",
            "//scripts:e2e_proofs",
        ],
    )

    # Job test-arm64: the hosted named Go dispatch's routing, exact checkout and evidence.
    tool_harness_test(
        name = "named_go_test_test",
        src = "named-go-test.test.sh",
        data = [
            "named-go-test.sh",
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "workflow_expressions.py",
            "//:.github/workflows/e2e.yaml",
            "//bazel:bazel_patterns.py",
            "//packages/envoy/scripts:database-skips.sh",
            "//scripts/e2e/lib:daemon-go-job-envoy.py",
            "//scripts/e2e/lib:daemon-go-job-run.sh",
            "//scripts/e2e/lib:daemon-go-skip-report.jq",
        ],
        tools = [
            "jq",
            "pyyaml",
        ],
    )

    # Job test-arm64: go_build_tags.py's cross-platform tag sets, and the vet commands that
    # //bazel/go:defs.bzl's go_vet_darwin and go_code_rules_vet run for each set, and the local
    # code-rule vet's cache key.
    tool_harness_test(
        name = "go_build_tags_test",
        src = "go-build-tags.test.sh",
        data = [
            "go-vet-tool.sh",
            "go_build_tags.py",
            "test-lib.sh",
            "//bazel/go:defs.bzl",
            "//packages/envoy/scripts:code-rules-vet.sh",
        ],
        tools = ["go_sdk", "jq"],
    )

    # Job test-arm64: go_name_lists.py over wrapped Go targets, with a stand-in Bazel that answers
    # its one query from a fixture graph: each wrapper read as its inner under its own label, rules
    # 1 to 5 through wrappers (the plugin-pack part among them, and parts of other builds and run
    # shapes for rule 5), a wrapper whose args name its inner in no $(rootpath), a test name only a
    # block comment and a raw string write, a test after a string's escaped backslash and a rune's
    # escaped quote, and a failed query. go_build_tags.py lists the fixture's test files with the
    # go on PATH.
    tool_harness_test(
        name = "go_name_lists_test",
        src = "go-name-lists.test.sh",
        data = [
            "go_build_tags.py",
            "go_name_lists.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
        tools = ["go_sdk"],
    )

    # Job test-arm64: the edited-migrations check's choice of base (fixture git remotes; no
    # GitHub), in checkouts the history step (fetch-main-history.sh) made whole, and its refusal of
    # a shallow one.
    harness_test(
        name = "edited_migrations_base_test",
        src = "edited-migrations-base.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: with-legion-base.sh over a scratch git repository: a base sets the variable
    # the command reads; the no-base fact runs the command with no variable set; the fact beside a
    # base, a CI_COMPARISON_KIND of another value, and no base at all each refuse.
    harness_test(
        name = "with_legion_base_test",
        src = "with-legion-base.test.sh",
        data = [
            "test-lib.sh",
            "with-legion-base.sh",
        ],
    )

    # Job test-arm64: the one fetch of history every CI job that reads history makes, HEAD's and
    # main's history and the release tags without their files (a fixture git remote; pkill and
    # pgrep stand-ins).
    harness_test(
        name = "fetch_main_history_test",
        src = "fetch-main-history.test.sh",
        data = [
            "fetch-main-history.sh",
            "test-lib.sh",
        ],
    )

    # Run the report wrapper and reader with the pinned Bun and fixture tests.
    tool_harness_test(
        name = "bun_test_reports_test",
        src = "bun_test_reports.test.sh",
        data = [
            "bun_test_record.py",
            "bun_test_reports.py",
            "bun_test_run.py",
            "test-lib.sh",
            "//:.bun-version",
        ],
        tools = ["bun"],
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

    # Build a scratch module with the pinned Go SDK and private Go caches.
    tool_harness_test(
        name = "go_cache_working_set_test",
        src = "go-cache-working-set.test.sh",
        data = [
            "go-cache-working-set.sh",
            "test-lib.sh",
            "//packages/daemon:go.mod",
            "//packages/envoy:go.mod",
        ],
        tools = ["go_sdk"],
    )

    # Retained expression/matrix reader regressions and real ci.yaml concurrency, scope, and
    # comparison/MIGRATION_BASE handoff checks (running edited-migrations-base.sh over a fixture git
    # remote). Its verdict-name case reads the merge bot's verdict names for the split and one-job
    # workflows and the split runtime stand-in's job list. It reads the workflows with PyYAML.
    tool_harness_test(
        name = "workflow_expressions_test",
        src = "workflow-expressions.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-main-history.sh",
            "workflow_expressions.py",
            "//:.github/workflows/ci.yaml",
            "//packages/envoy/cmd/dispatch:testdata/merge-bot-runtime/jobs.json",
            "//packages/envoy/internal/contracts:ci_ok.go",
            "//packages/envoy/internal/dispatch/mergebot:ready.go",
            "//packages/envoy/internal/dispatch/mergebot/runner:testdata/native/50944622511/ci.yaml",
        ],
        tools = ["pyyaml"],
    )

    # ci.yaml's routes: ci-route.sh's one case per route and per refusal, each run through the
    # script and through each job condition of ci.yaml with the shared evaluator, the broken copies
    # that must disagree, ci-ok's verdict over fixtures of its needs, a planted planning fault
    # (targets failed or skipped) that starts no build or test job and fails ci-ok naming targets,
    # or, on a named or release dispatch, fails the run, the jobs each route starts with each test
    # job at its most legs (targets.py's JOBS), the steps an empty leg runs, every step and
    # composite-action step a merge group runs that the merge bot's staging push runs too, each step
    # that push or the captured one-job workflow's push runs, including runner steps, placed as setup
    # or work, and the gate's outputs through ci.yaml's wiring with a stand-in for GitHub.
    # It reads the workflows with the declared PyYAML.
    tool_harness_test(
        name = "ci_route_test",
        src = "ci-route.test.sh",
        data = [
            "ci-ok-judge.sh",
            "ci-route.sh",
            "ci-targets/cancel-runs.sh",
            "ci-targets/fake-gh.py",
            "ci-targets/gate.py",
            "ci-targets/gate.sh",
            "ci-targets/pr-state.sh",
            "ci-targets/select.sh",
            "ci-targets/targets.py",
            "gh-read.sh",
            "leg_selection.py",
            "workflow_expressions.py",
            "//.github/actions:tree",
            "//:github_workflows",
            "//packages/envoy/internal/dispatch/mergebot:staging_recovery.go",
            "//packages/envoy/internal/dispatch/mergebot/runner:testdata/native/50944622511/ci.yaml",
        ],
        tools = ["pyyaml"],
    )

    # Job test-arm64: ci-log-guard.sh under bash and dash, over a stand-in client that plants each
    # workflow command form on both streams, read in the runner's four stream orders; and each
    # inline copy of the guard that a step of any workflow or action file defines, found with the
    # declared PyYAML, driven the same way, each npm publish step whole, its own workflow commands
    # through the writer beside the guard (ci-log-command). The data holds every workflow and action
    # file.
    tool_harness_test(
        name = "ci_log_guard_test",
        src = "ci-log-guard.test.sh",
        data = [
            "ci-log-parse.py",
            "test-lib.sh",
            ":ci_log_command",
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
            "ci-log-command.test.py",
            "ci-log-parse.py",
            "ci-log-templates.txt",
            "test-lib.sh",
            ":ci_log_command",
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
            "ci_log_command_test.py",
            ":ci_log_command",
        ],
    )

    # Job test-arm64: ci-file-command.sh under bash and dash, its records read with the runner's
    # env and PATH file rules, each refusal beside a control that writes; the real file-command step
    # bodies the test's rows name, with planted values and helper-removed controls; and each write
    # in a step of a workflow or action file in its list of converted files, found with the
    # declared PyYAML. The rows and the list draw from every workflow and action file, which the
    # data holds.
    tool_harness_test(
        name = "ci_file_command_test",
        src = "ci-file-command.test.sh",
        data = [
            "ci-file-command.sh",
            "ci-file-command.test.py",
            "ci-log-templates.txt",
            ":ci_log_command",
            "//:github_workflows",
            "//.github/actions:tree",
        ],
        tools = ["pyyaml"],
    )

    # The targets job's selection: each route's population, the classes, the merge-group-excluded,
    # graph-audit and ci-shared-image exclusions, a pull request's impacted tests, its leaving out
    # of each test whose timeout is long or eternal, that is external or that reads the listener
    # image, and its build list, the release population, the bootstrap's dealt partition and the
    # times table's packed one, each leg's flags and time limit, the manifest and the browser rows
    # it writes, and bazel-diff's invocation, over a fixture graph a fake `bazel query` answers and
    # a fake bazel-diff over a scratch git repository; and that --config=ci keeps going after a
    # failure, over .bazelrc and setup-bazel's home rc.
    harness_test(
        name = "ci_targets_test",
        src = "ci-targets/targets.test.sh",
        data = [
            "ci-targets/impacted.sh",
            "ci-targets/targets.py",
            "//:.bazelrc",
            "//.github/actions/setup-bazel:home_rc",
        ],
    )

    # The pull request's gate (gate.py): each row of its decision table, each with a planted fault
    # its row catches; and gate.sh, pr-state.sh and cancel-runs.sh over a stand-in gh that counts
    # their calls, two heads in either order and label runs crossed with a change of head among
    # them.
    harness_test(
        name = "ci_gate_test",
        src = "ci-targets/gate.test.sh",
        data = [
            "ci-targets/cancel-runs.sh",
            "ci-targets/fake-gh.py",
            "ci-targets/gate.py",
            "ci-targets/gate.sh",
            "ci-targets/pr-state.sh",
            "gh-read.sh",
        ],
    )

    # The live test times (live-times.sh): fetch's choice of the newest table of a run on main and
    # its fallbacks, and fold's runs, their order and the runs it leaves out, over a stand-in gh
    # and a stand-in bazel.
    harness_test(
        name = "ci_live_times_test",
        src = "ci-targets/live-times.test.sh",
        data = [
            "ci-targets/live-times.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: graph-checks.sh, the one command of the graph checks, over stand-ins of the
    # programs it runs: their order, each ceiling, a failed and a stopped check, the ExecutedByCI
    # file it hands the graph-input checker, given or asked of Bazel, and the one rule-graph file
    # (--rules) it hands the inventory, the audit's two programs and the stamped binaries, a new one
    # for each run.
    harness_test(
        name = "graph_checks_test",
        src = "graph-checks.test.sh",
        data = [
            "graph-checks.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: check-planted-modes.sh, which graph-checks.sh runs on the checkout, over a
    # scratch repository that stores one planted file 100644 and one 100755: the executable one
    # fails, the stored mode is read and not the file system's, and a listing of nothing is refused.
    harness_test(
        name = "check_planted_modes_test",
        src = "check-planted-modes.test.sh",
        data = [
            "check-planted-modes.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: stamped_binaries.py, which graph-checks.sh runs on the checkout, over a scratch
    # repository whose main packages reach a stand-in nativeclient, a stand-in status command and a
    # --rules graph: a go_binary's x_defs key, and each Dockerfile, script and workflow build that
    # the declared Go builds and go version -m reads, stamped or not, a package with no build, the
    # status command's failures and a failed query.
    tool_harness_test(
        name = "stamped_binaries_test",
        size = "small",
        src = "stamped-binaries.test.sh",
        data = [
            "stamped_binaries.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
        tools = ["go_sdk"],
    )

    # Job test-arm64: graph_inputs.py over a scratch checkout and a stand-in Bazel.
    harness_test(
        name = "graph_inputs_test",
        src = "graph-inputs.test.sh",
        data = [
            "ci-targets/targets.py",
            "graph_inputs.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
        ],
    )
