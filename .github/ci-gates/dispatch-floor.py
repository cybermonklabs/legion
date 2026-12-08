# The named live proof builds internal/daemon with e2e, never runs the tagged package suite.
# The control archives a fixed daemon commit and copies only the same proof fixtures into it.
FLOOR_JOB = "dispatch-floor"
FLOOR_STEP = "Start a todo root on the Dispatch floor"
FLOOR_CONTROL_STEP = "Require the pre-fix daemon to fail root-start"
FLOOR_ENTRY = "scripts/e2e/dispatch-floor.sh"
FLOOR_HARNESS = "scripts/e2e/lib/live-daemon-proof.sh"
GATE = gate("dispatch_floor", FLOOR_JOB, runs=[
    script_run(FLOOR_HARNESS,
               'go -C "$root/packages/daemon" test -c -tags e2e "${ldflags[@]}" -o "$1" ./internal/daemon',
               at(FLOOR_JOB, FLOOR_STEP) + " and " + at(FLOOR_JOB, FLOOR_CONTROL_STEP),
               DAEMON, ["./internal/daemon"], tags="e2e"),
    ceiling_run(FLOOR_JOB),
], reads=reads(
    (FLOOR_ENTRY, at(FLOOR_JOB, FLOOR_STEP) + " and " + at(FLOOR_JOB, FLOOR_CONTROL_STEP)),
    (FLOOR_HARNESS, f"{FLOOR_ENTRY} sources the live-proof harness"),
    ("scripts/e2e/lib/transcript.sh", f"{FLOOR_HARNESS} sources transcript capture"),
    ("scripts/e2e/lib/run-verdict.sh", f"{FLOOR_HARNESS} sources the run verdict"),
    ("scripts/e2e/lib/loopback-dsn.sh", f"{FLOOR_HARNESS} sources the loopback DSN guard"),
    ("scripts/e2e/lib/go-tests-passed.sh", f"{FLOOR_HARNESS} requires the named test's explicit PASS line"),
    ("scripts/e2e/lib/loopback-dsn.py", f"{FLOOR_HARNESS} checks the test server's loopback DSN"),
    (".github/dispatch-floor.yaml", f"{FLOOR_ENTRY} reads the one floor pin before the historical build"),
    (f"{ENVOY}/scripts/build-dispatch-build.sh", f"{FLOOR_ENTRY} restores or builds the pinned Dispatch"),
) + setup_go(FLOOR_JOB, f"{DAEMON}/go.mod")
  + setup_bun(FLOOR_JOB) + install_jj(FLOOR_JOB)
  + ceiling_reads(FLOOR_JOB) + service_settings_reads(FLOOR_JOB))
