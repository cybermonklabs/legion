# The go_cpu_test filter covers the credential non-disclosure cases. They use stand-in
# pg-counters programs and scratch directories, and read no network.
GATE = harness("go_cpu_test", "Check database-reading credential non-disclosure", f"{SCRIPTS}/go-cpu.test.sh", [
    (f"{SCRIPTS}/go-cpu-exec.py", "M4d checks the counter arguments and serialized wrapper row for credentials"),
    (f"{SCRIPTS}/pg-service-readings.py", "M4i checks counter arguments and service-reading stdout for credentials; it loads the wrapper's reader"),
])
