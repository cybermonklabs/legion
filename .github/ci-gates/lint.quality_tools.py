# The lint job's run of the tools module's integration tests, gated on a filter of its own: the
# tests its -run names, QUALITY_TOOLS_TESTS, are the one check that each tool of the quality report
# reads its real tool at its pin, and they can fail for a real reason only when the report's own
# files, the root configuration their fixtures copy or the lockfiles the npm tools' pins read
# change, while they install those tools and start two containers when they run. The lint job's
# `if:` tests no filter - it runs on every non-draft run - so this filter alone decides whether
# the step runs, and it reads it out of the list of the filters that matched, which ci.yaml hands
# the job (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).
GATE = gate("quality_tools", QUALITY_TOOLS_JOB, step=QUALITY_TOOLS_STEP, exact=[
    pinned_step(QUALITY_TOOLS_JOB, QUALITY_TOOLS_STEP, QUALITY_TOOLS_MODULE, QUALITY_TOOLS_SCRIPT, [
        (QUALITY_TOOLS_MODULE, [QUALITY_TOOLS_PACKAGE],
         f"go test -run of the integration tests in {QUALITY_TOOLS_PACKAGE}", {}),
    ]),
], reads=quality_tools_reads())
