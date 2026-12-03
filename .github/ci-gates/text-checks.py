# The text-check job: one `go test` of each module's text checks, in that module's own
# directory, the code-rule analyzers' tests and linux `go vet -vettool` pass over packages/envoy,
# the Dispatch API's kept static text and migration guards by name, the supervise table's two pure
# pins by name, and the tools module's unit tests. Three workspaces meet here - the root go.work
# binds packages/daemon and packages/envoy, packages/envoy/infra's own binds itself and
# packages/envoy, and tools/go.work binds tools alone - so each Run's workspace names the module
# files it reads. No Bun and no database: nothing here starts either, and the tools module's tests
# that need a real linter skip unless QUALITY_REQUIRE_TOOLS=1, which no step sets.

GATE = gate("text_checks", TEXT_CHECK_JOB, runs=[
    *[step_run(TEXT_CHECK_JOB, TEXT_CHECK_STEPS[module], TEXT_CHECK_TEXT, module, [TEXT_CHECK_PKG])
      for module in TEXT_CHECK_MODULES],
    step_run(TEXT_CHECK_JOB, LINT_STEP, LINT_TEXT, ENVOY, LINT_PKGS),
    step_run(TEXT_CHECK_JOB, TOOLS_TEST_STEP, "go test -count=1 ./...", "tools", ["./..."]),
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
    linux_code_rules_vet(TEXT_CHECK_JOB, ENVOY_LINUX_CODE_RULES_VET, ENVOY),
], reads=(setup_go(TEXT_CHECK_JOB, f"{ENVOY}/go.mod") + install_gotestsum(TEXT_CHECK_JOB)
          + linux_code_rules_vet_reads(TEXT_CHECK_JOB, ENVOY_LINUX_CODE_RULES_VET, ENVOY)
          + go_test_events(TEXT_CHECK_JOB)))
