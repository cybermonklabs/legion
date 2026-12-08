# The text-check job: one `go test` of each module's text checks, in that module's own
# directory, the Dispatch API's source guards by name, the supervise table's two pure
# pins by name, and the tools module's unit tests. Four workspaces meet here - the root go.work
# binds packages/daemon and packages/envoy, packages/envoy's own binds itself alone,
# packages/envoy/infra's own binds itself and packages/envoy, and tools/go.work binds tools alone -
# so each Run's workspace names the module files it reads. Bun is set up for the tools module's
# tests alone: legion-carry's specifier pass runs TypeScript's parser in Bun, from the bun.lock its
# own package embeds, so no step installs the workspace's dependencies (setup_bun, not bun_job). No
# database: nothing here starts one.
#
# The mise tasks are pinned to their commands and directories. Their group and the tools tests
# run through the harness pool; its wait is the verdict on both entries.

GATE = gate("text_checks", TEXT_CHECK_JOB, exact=[
    # Each module's text checks, one package in the module's own directory.
    *[task_pin(TEXT_CHECK_JOB, TEXT_CHECK_STEPS[module], module,
               f"go test -json -count=1 {TEXT_CHECK_PKG}", [
        (module, [TEXT_CHECK_PKG], f"go test -count=1 {TEXT_CHECK_PKG}", {}),
    ]) for module in TEXT_CHECK_MODULES],
    # The static tests by name. A -run moves no closure - the whole package compiles whichever
    # tests the run selects - so the Run is the plain go test of the package, which is why this
    # gate reads everything the API's tests read.
    task_pin(TEXT_CHECK_JOB, GUARD_STEP, ENVOY, GUARD_SCRIPT, [
        (ENVOY, [GUARD_PACKAGE], f"go test -run of the API's source-check tests in {GUARD_PACKAGE}", {}),
    ]),
    # The supervise table's two pure pins by name (SUPERVISE_TABLE_TESTS), which the
    # daemon-go plain step skips: its Run is the plain go test of the package, since the step
    # compiles every test file of internal/supervise whichever two the -run then selects.
    task_pin(TEXT_CHECK_JOB, SUPERVISE_TABLE_STEP, DAEMON, SUPERVISE_TABLE_SCRIPT, [
        (DAEMON, [f"./{SUPERVISE_TABLE_PACKAGE}/"],
         f"go test -run of the table's two pure pins in {SUPERVISE_TABLE_PACKAGE}", {}),
    ]),
    # The tools module's unit tests, from inside tools/, its own workspace; queued after the step
    # that points origin/main at the commit TestRegistryMoves reads.
    pinned_step(TEXT_CHECK_JOB, TOOLS_TEST_STEP, "tools",
                pooled("tools", "tools", f"{gotestsum_prefix('tools')} -count=1 ./..."), [
        ("tools", ["./..."], "go test -count=1 ./...", {}),
    ]),
], reads=(setup_go(TEXT_CHECK_JOB, f"{ENVOY}/go.mod") + install_gotestsum(TEXT_CHECK_JOB)
          + go_test_events(TEXT_CHECK_JOB) + harness_pool_reads(TEXT_CHECK_JOB)
          + install_jj(TEXT_CHECK_JOB) + setup_bun(TEXT_CHECK_JOB) + reads(
    (EDITED_MIGRATIONS_BASE, f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)} runs it for the commit TestRegistryMoves reads as origin/main"),
    (".github/scripts/fetch-depth-if-shallow.sh",
     f"{at(TEXT_CHECK_JOB, TOOLS_MAIN_STEP)}: edited-migrations-base.sh fetches that commit through it"),
)))
