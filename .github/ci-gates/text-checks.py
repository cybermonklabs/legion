# The text-check job: one `go test` of each module's text checks, in that module's own
# directory, the Dispatch API's source guards by name, the supervise table's two pure
# pins by name, and the tools module's unit tests. Four workspaces meet here - the root go.work
# binds packages/daemon and packages/envoy, packages/envoy's own binds itself alone,
# packages/envoy/infra's own binds itself and packages/envoy, and tools/go.work binds tools alone -
# so each Run's workspace names the module files it reads. No Bun and no database: nothing here
# starts either, and the tools module's tests that need a real linter, QUALITY_TOOLS_TESTS, are left
# out by name: they need QUALITY_REQUIRE_TOOLS=1, which the lint job's step of its own sets, and
# without it each fails on GitHub Actions (.github/ci-gates/lint.quality_tools.py). So is the models
# runner's Apalache server test, APALACHE_SERVER_TESTS, which needs MODELS_JAVA=1 and the pinned
# Quint and Apalache that the lint job's step of its own installs
# (.github/ci-gates/lint.apalache_server.py).
GATE = gate("text_checks", TEXT_CHECK_JOB, runs=[
    *[step_run(TEXT_CHECK_JOB, TEXT_CHECK_STEPS[module], TEXT_CHECK_TEXT, module, [TEXT_CHECK_PKG])
      for module in TEXT_CHECK_MODULES],
], exact=[
    # The static tests by name: a -run is outside the simple form, so the step is
    # pinned whole. A -run moves no closure - the whole package compiles whichever tests the
    # run selects - so the Run is the plain go test of the package, which is why this gate
    # reads everything the API's tests read.
    pinned_step(TEXT_CHECK_JOB, GUARD_STEP, ENVOY, GUARD_SCRIPT, [
        (ENVOY, [GUARD_PACKAGE], f"go test -run of the API's source-check tests in {GUARD_PACKAGE}", {}),
    ]),
    # The supervise table's two pure pins by name (SUPERVISE_TABLE_TESTS), which the
    # daemon-go plain step skips: pinned whole for the same reason, and its Run is the plain
    # go test of the package, since the step compiles every test file of internal/supervise
    # whichever two the -run then selects.
    pinned_step(TEXT_CHECK_JOB, SUPERVISE_TABLE_STEP, DAEMON, SUPERVISE_TABLE_SCRIPT, [
        (DAEMON, [f"./{SUPERVISE_TABLE_PACKAGE}/"],
         f"go test -run of the table's two pure pins in {SUPERVISE_TABLE_PACKAGE}", {}),
    ]),
    # The tools module's tests less its integration tests and the Apalache server test, which the
    # -skip leaves to the lint job (QUALITY_TOOLS_TESTS and APALACHE_SERVER_TESTS): a -skip is outside
    # the simple form too, so the step is pinned whole, and its Run is the plain go test of the module,
    # since the step compiles every test file of it whichever tests the -skip leaves out.
    pinned_step(TEXT_CHECK_JOB, TOOLS_TEST_STEP, QUALITY_TOOLS_MODULE, TOOLS_TEST_SCRIPT, [
        (QUALITY_TOOLS_MODULE, ["./..."], "go test -skip of the tools module's integration tests and the Apalache server test in ./...", {}),
    ]),
], reads=(setup_go(TEXT_CHECK_JOB, f"{ENVOY}/go.mod") + go_test_runner(TEXT_CHECK_JOB)
          + install_jj(TEXT_CHECK_JOB) + reads(
    (EDITED_MIGRATIONS_BASE, f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)} runs it for the commit TestRegistryMoves reads as origin/main"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)}: edited-migrations-base.sh fetches that commit through it"),
)))
