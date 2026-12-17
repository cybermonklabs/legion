"""The machinery of a ci.yaml run: its routes, the targets job's selection, the legs and their
evidence, the graph checks, the change base and fetches, and the Go and Bun records a leg keeps.

Each is a target of //.github/scripts: its BUILD.bazel calls ci_run_targets()."""

load("//bazel/sh:defs.bzl", "harness_test")

def ci_run_targets():
    """Declares the targets."""
    # Job test-arm64: the steps of a test job's leg (ci-leg.sh): the validated empty part and each
    # refusal of the targets job's selection by name, the change base in the checkout (through
    # edited-migrations-base.sh, which fetches through fetch-depth-if-shallow.sh), what prepare
    # readies from the part (the Go modules, the listener and held-port image
    # builds, gh_read_test's Runner.Worker case and the contract-order stamp), the frozen
    # runtime.bazelrc, the ordinary run, the scheduled daily pair, the leg verdict and the merge
    # bot's failed-target step (leg-attribute.sh), which ci.yaml's own step runs as the workflow
    # writes it, read with the shared evaluator (workflow_expressions.py). Stand-in
    # Bazel, Docker, Git and Go, and stand-in gh-read.test.sh and dispatch-e2e-prepare.sh, answer
    # every command of theirs but `bazel-cache verdict`, which CI_LEG_TEST_BAZEL_CACHE makes the
    # real reader, so the FLAKY control is that reader's judgment of the captured flaky shape.
    harness_test(
        name = "ci_leg_test",
        src = "ci-leg.test.sh",
        data = [
            "ci-leg.sh",
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "leg-attribute.sh",
            "leg-evidence.sh",
            "test-lib.sh",
            "workflow_expressions.py",
            "//:github_workflows",
            "//tools:bazelci_testdata_leg",
            "//tools/bazelci/cmd/bazel-cache",
        ],
        env = {"CI_LEG_TEST_BAZEL_CACHE": "$(rootpath //tools/bazelci/cmd/bazel-cache)"},
    )

    # Job test-arm64: the evidence a leg keeps beside a run's BEP (leg-evidence.sh), over the
    # captured cold and flaky shapes.
    harness_test(
        name = "leg_evidence_test",
        src = "leg-evidence.test.sh",
        data = [
            "leg-evidence.sh",
            "test-lib.sh",
            "//tools:bazelci_testdata_leg",
        ],
    )

    # The Go CPU and kept-proof reader over captured artifacts served by a stand-in gh. Cases
    # exercise fixture Go modules and current or historical job evidence without network reads.
    harness_test(
        name = "go_cpu_record_test",
        src = "go_cpu_record.test.sh",
        data = native.glob(["testdata/go-cpu/**"]) + [
            "go-cpu-runner.py",
            "go_build_tags.py",
            "go_cpu_record.py",
            "leg_selection.py",
            "test-lib.sh",
        ],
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

    # The one reader of a run's leg inventory that coverage and coverage-list --from-bep share:
    # the started jobs' legs on each route, what each leg owes, a manifest from before `started`,
    # and each refusal, over manifests written as the targets job writes them.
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
            "fetch-depth-if-shallow.sh",
            "postgres-service-settings.sh",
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

    # Job test-arm64: go_build_tags.py's cross-platform tag sets, and the Darwin vet command that
    # //bazel/go:defs.bzl's go_vet_darwin runs for each set.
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
    # 1 to 4 through wrappers (the plugin-pack part among them), a wrapper whose args name its inner
    # in no $(rootpath), a test name only a block comment and a raw string write, a test after a
    # string's escaped backslash and a rune's escaped quote, and a failed query. go_build_tags.py
    # lists the fixture's test files with the go on PATH.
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

    # Job test-arm64: the edited-migrations check's choice of base (fixture git remotes; no GitHub).
    harness_test(
        name = "edited_migrations_base_test",
        src = "edited-migrations-base.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: the fetch that gives a depth to a shallow checkout alone (fixture git remotes;
    # no GitHub).
    harness_test(
        name = "fetch_depth_if_shallow_test",
        src = "fetch-depth-if-shallow.test.sh",
        data = [
            "fetch-depth-if-shallow.sh",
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
            "fetch-depth-if-shallow.sh",
            "test-lib.sh",
            "with-legion-base.sh",
        ],
    )

    # Job test-arm64: the fetch of main's history and the release tags that the two-build jobs and
    # the browser suite's multiprocess job run (a fixture git remote; pkill and pgrep stand-ins).
    harness_test(
        name = "fetch_main_history_test",
        src = "fetch-main-history.test.sh",
        data = [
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
            "test-lib.sh",
            "//:.bun-version",
        ],
    )

    # Job test-arm64: the machine watch. It starts the watch in a user, mount and PID namespace of
    # its own (unshare, setpriv) and mounts tmpfs there, which the sandbox's own namespaces refuse;
    # the job lets unprivileged user namespaces first (sudo sysctl). Under GITHUB_ACTIONS a refused
    # namespace fails the harness rather than skipping it: no-sandbox.
    harness_test(
        name = "disk_watch_test",
        src = "disk_watch.test.sh",
        data = [
            "disk_watch.py",
            "test-lib.sh",
        ],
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
            "go-cache-working-set.sh",
            "test-lib.sh",
            "//packages/daemon:go.mod",
            "//packages/envoy:go.mod",
        ],
    )

    # Job test-arm64: the Go CPU record's wrapper and runner. Its W12 case runs the host go's go
    # test, go run, go vet and go list through the wrapper over a scratch module that imports
    # nothing, with a build cache, module cache and GOFLAGS of its own; its runner cases read
    # fixtures captured from real runners.
    harness_test(
        name = "go_cpu_test",
        src = "go-cpu.test.sh",
        data = native.glob(["testdata/go-cpu/**"]) + [
            "go-cpu-exec.py",
            "go-cpu-runner.py",
            "test-lib.sh",
        ],
    )

    # Retained expression/matrix reader regressions and real ci.yaml concurrency, scope, and
    # comparison/MIGRATION_BASE handoff checks (running edited-migrations-base.sh over a fixture git
    # remote).
    harness_test(
        name = "workflow_expressions_test",
        src = "workflow-expressions.test.sh",
        data = [
            "edited-migrations-base.sh",
            "fetch-depth-if-shallow.sh",
            "workflow_expression_unit_cases.py",
            "workflow_expressions.py",
            "//:.github/workflows/ci.yaml",
        ],
    )

    # ci.yaml's routes: ci-route.sh's one case per route and per refusal, each run through the
    # script and through each job condition of ci.yaml (and of the two native leg workflows it
    # calls) with the shared evaluator, the broken copies that must disagree, ci-ok's verdict over
    # fixtures of its needs, the jobs each route starts with each test job at its most legs
    # (targets.py's JOBS), the steps an empty leg runs, and the native legs' merge-bot steps, whose
    # decision (native-attribute.sh) runs over each route's selection.
    harness_test(
        name = "ci_route_test",
        src = "ci-route.test.sh",
        data = [
            "ci-route.sh",
            "ci-targets/targets.py",
            "native-attribute.sh",
            "workflow_expressions.py",
            "//:github_workflows",
        ],
    )

    # Jobs envoy-go-legs and envoy-go-race-docs: the merge bot's evidence of a failed native leg
    # (native-attribute.sh), its decision and its writer's command line over a stand-in Bazel, and
    # the two workflows' own merge-bot steps run as each writes them, read with the shared
    # evaluator (workflow_expressions.py).
    harness_test(
        name = "native_attribute_test",
        src = "native-attribute.test.sh",
        data = [
            "native-attribute.sh",
            "test-lib.sh",
            "workflow_expressions.py",
            "//:github_workflows",
        ],
    )

    # The targets job's selection: each route's population, the classes, the slow,
    # merge-group-placement, merge-group-excluded, native-envoy-go and graph-audit exclusions, the
    # release population, the bootstrap's dealt partition and the times table's packed one, each
    # leg's flags and time limit, the manifest and the browser rows it writes, the placement tags
    # that cannot be combined, and bazel-diff's invocation, over a fixture graph a fake `bazel
    # query` answers and a fake bazel-diff over a scratch git repository.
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

    # Job test-arm64: graph-checks.sh, the one command of the graph checks, over stand-ins of the
    # programs it runs: their order, each ceiling, a failed and a stopped check, the ExecutedByCI
    # file it hands the graph-input checker, given or asked of Bazel, and the one rule-graph file
    # (--rules) it hands every check, a new one for each run.
    harness_test(
        name = "graph_checks_test",
        src = "graph-checks.test.sh",
        data = [
            "graph-checks.sh",
            "test-lib.sh",
        ],
    )

    # Job test-arm64: graph_inputs.py, the retained graph-input checker, over a scratch checkout and
    # a stand-in Bazel: an executed file no test reads, a directory file its reader does not hold,
    # or holds only through a generated file, a pin, bazel-diff's go.work answer, an ignored
    # directory, the tree aggregates, and a failed query, asked once, and one that fails after its
    # answer, each of which fails only the cases that read the graph.
    harness_test(
        name = "graph_inputs_test",
        src = "graph-inputs.test.sh",
        data = [
            "graph_inputs.py",
            "test-lib.sh",
            "//bazel:bazel_patterns.py",
            "//bazel:tree_aggregates.py",
        ],
    )
