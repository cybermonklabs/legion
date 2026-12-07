# The dispatch_migration_locks filter's gate: what job dispatch-migration-locks reads. Its steps
# share .github/workflows/ci-job-dispatch-multiprocess.yaml with dispatch-multiprocess: ci.yaml's
# job of that id calls the file, as dispatch-multiprocess does
# (.github/ci-notes/ci.md#two-jobs-that-call-one-file).
#
# The job builds cmd/dispatch-migration-locks, runs its check on this change, then runs the
# package's tests. The two go commands' closure is the check's code and what it imports, the
# store's runner and pgmigrate's readers among them, with every file they embed: the store's
# migrations, which the store embeds whole, and the every-page list, which the command embeds. The
# test files' //ci: lines declare what the tests read outside the package. Declared here is what
# the job's own steps read beyond that: the files the check reads through git rather than through
# a compile, the release script it runs, and the job's setup, its Postgres checks and its upload.
MIGRATION_LOCKS_BUILD_STEP = "Build the migration lock check"
MIGRATION_LOCKS_BUILD_SCRIPT = 'go build -o "$RUNNER_TEMP/dispatch-migration-locks" ./cmd/dispatch-migration-locks'
MIGRATION_LOCKS_CHECK_STEP = "Check each forward migration the change adds"
MIGRATION_LOCKS_TEST_STEP = "Test the migration lock check"
MIGRATION_LOCKS_TEST_TEXT = (f"{gotestsum_prefix(MIGRATION_LOCKS_JOB, verbose=True)} -count=1 -timeout 30m -v "
                             + " ".join(MIGRATION_LOCKS_PKGS))
GATE = gate("dispatch_migration_locks", MIGRATION_LOCKS_JOB, runs=[
    # The check's databases are on the job's service, so the job checks that the service allows a
    # Dispatch lane's connections, as dispatch-multiprocess does.
    ceiling_run(MIGRATION_LOCKS_JOB),
    step_run(MIGRATION_LOCKS_JOB, MIGRATION_LOCKS_TEST_STEP, MIGRATION_LOCKS_TEST_TEXT, ENVOY, MIGRATION_LOCKS_PKGS),
], exact=[
    # The build names an output (-o), which the simple form does not reduce, so the step is pinned
    # whole; it compiles the package the test step tests.
    pinned_step(MIGRATION_LOCKS_JOB, MIGRATION_LOCKS_BUILD_STEP, ENVOY, MIGRATION_LOCKS_BUILD_SCRIPT, [
        (ENVOY, MIGRATION_LOCKS_PKGS, "go build -o of the check the next step runs", {"mode": "build"}),
    ]),
], reads=reads(
    (f"{ENVOY}/internal/dispatch/store/migrations/**",
     f"{at(MIGRATION_LOCKS_JOB, MIGRATION_LOCKS_CHECK_STEP)} lists the forward migrations HEAD adds under it since the "
     "merge base (`packages/envoy/cmd/dispatch-migration-locks/change.go#readChange`) and reads every file of it at "
     "the merge base (`packages/envoy/cmd/dispatch-migration-locks/change.go#readBaseSet`), through git"),
    (f"{ENVOY}/scripts/build-dispatch-build.sh",
     f"{at(MIGRATION_LOCKS_JOB, MIGRATION_LOCKS_CHECK_STEP)} runs it with --previous-release --resolve for the newest "
     "release (`packages/envoy/cmd/dispatch-migration-locks/change.go#resolveRelease`)"),
) + ceiling_reads(MIGRATION_LOCKS_JOB) + service_settings_reads(MIGRATION_LOCKS_JOB)
  + setup_go(MIGRATION_LOCKS_JOB, f"{ENVOY}/go.mod") + install_gotestsum(MIGRATION_LOCKS_JOB)
  + go_test_events(MIGRATION_LOCKS_JOB))
