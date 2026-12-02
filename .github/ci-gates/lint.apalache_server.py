# The lint job's run of the models runner's Apalache server test, gated on a filter of its own:
# the test its -run names, APALACHE_SERVER_TESTS, is the one check that the run's one Apalache
# server writes the bytes a server per transpile writes, and it can fail for a real reason only
# when the models tool, the repository's models, the paths their manifest names or the pinned
# Quint, Java runtime and Apalache change, while it installs those tools and starts Apalache when
# it runs. The lint job's `if:` tests no filter - it runs on every non-draft run - so this filter
# alone decides whether its two steps run, and each reads it out of the list of the filters that
# matched, which ci.yaml hands the job (.github/ci-notes/ci.md#one-list-for-the-test-jobs-step-gates).
# A -run is outside the simple form, so the step is pinned whole; it moves no closure, so its Run
# is the plain go test of the package, which compiles every test file of it.
GATE = gate("apalache_server", APALACHE_SERVER_JOB, step=APALACHE_SERVER_STEP, exact=[
    pinned_step(APALACHE_SERVER_JOB, APALACHE_SERVER_STEP, QUALITY_TOOLS_MODULE, APALACHE_SERVER_SCRIPT, [
        (QUALITY_TOOLS_MODULE, [APALACHE_SERVER_PACKAGE],
         f"go test -run of the Apalache server test in {APALACHE_SERVER_PACKAGE}", {}),
    ]),
], reads=apalache_server_reads())
