# The dispatch_lock_order filter's gate: what job dispatch-lock-order reads. Its steps are the
# second job of ci-job-dispatch-memory.yaml (.github/ci-notes/ci.md#two-jobs-that-call-one-file);
# its step runs LOCK_ORDER_SCRIPT, whose LOCK_ORDER_TESTS are the Dispatch server's concurrent write
# tests, run with the advisory-lock registry's recorder on, then every test of the registry's
# package: the lock-order tests over the records and the registry's key, row, migration and timer
# tests. Each go test of the script is a Run pinned to its line. The file's third job,
# CISTORE_MEMORY_JOB, runs under dispatch-memory alone (its `if:`), but its id names no caller, so
# ci_filter_coverage.called_job_owners reads it as every caller's, this job's too, and this gate
# lists its step as dispatch-memory's gate does.
LOCK_ORDER_JOB = "dispatch-lock-order"
LOCK_ORDER_STEP = "The concurrent write tests, and the lock order they recorded"
LOCK_ORDER_SCRIPT = ".github/scripts/dispatch-lock-order.sh"
LOCK_ORDER_WRITE_TESTS = (
    'gotestsum --jsonfile "$events/dispatch-lock-order-$name.jsonl" --format standard-verbose --raw-command -- '
    'go test -json -count=1 -timeout 20m -v -run "$pattern" "./$pkg"')
LOCK_ORDER_ORDER_TESTS = (
    'DISPATCH_LOCK_ORDER_PACKAGES="${binaries[*]}" gotestsum --jsonfile "$events/dispatch-lock-order.jsonl" '
    '--format standard-verbose --raw-command -- go test -json -count=1 -v ./internal/dispatch/store/advisorystore')
GATE = gate("dispatch_lock_order", LOCK_ORDER_JOB, runs=[
    script_run(LOCK_ORDER_SCRIPT, LOCK_ORDER_WRITE_TESTS, f"run by {at(LOCK_ORDER_JOB, LOCK_ORDER_STEP)}", ENVOY,
               ["./internal/dispatch/access", "./internal/dispatch/api", "./internal/dispatch/events",
                "./internal/dispatch/prioritystore",
                "./internal/dispatch/store"]),
    script_run(LOCK_ORDER_SCRIPT, LOCK_ORDER_ORDER_TESTS, f"run by {at(LOCK_ORDER_JOB, LOCK_ORDER_STEP)}", ENVOY,
               ["./internal/dispatch/store/advisorystore"]),
], exact=[
    pinned_step(CISTORE_MEMORY_JOB, CISTORE_MEMORY_STEP, ENVOY, CISTORE_MEMORY_SCRIPT, [
        (ENVOY, ["./internal/cistore"], "go test -tags memory ./internal/cistore", {"tags": "memory"}),
    ], workflow=job_file(LOCK_ORDER_JOB)),
], reads=reads(
    (LOCK_ORDER_SCRIPT, f"{at(LOCK_ORDER_JOB, LOCK_ORDER_STEP)} runs it"),
    (".github/scripts/postgres-service-address.sh",
     at(LOCK_ORDER_JOB, "Read the service's own address") + " runs it, and "
     + at(LOCK_ORDER_JOB, LOCK_ORDER_STEP) + " reaches Postgres at the address it prints"),
    (TAGGED_TESTS, f"{at(CISTORE_MEMORY_JOB, CISTORE_MEMORY_STEP, job_file(LOCK_ORDER_JOB))} takes its -run from it"),
) + service_settings_reads(LOCK_ORDER_JOB) + setup_go(LOCK_ORDER_JOB, f"{ENVOY}/go.mod")
  + install_gotestsum(LOCK_ORDER_JOB) + go_test_events(LOCK_ORDER_JOB)
  + install_gotestsum(CISTORE_MEMORY_JOB, job_file(LOCK_ORDER_JOB))
  + go_test_events(CISTORE_MEMORY_JOB, job_file(LOCK_ORDER_JOB)))
