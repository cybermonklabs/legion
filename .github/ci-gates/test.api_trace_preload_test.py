# The independent Node24 diagnostics trace, driven by real local HTTP clients.
GATE = harness("api_trace_preload_test", "Test the independent Node API trace",
        f"{SCRIPTS}/api-trace-preload.test.cjs", [
    (f"{SCRIPTS}/api-trace-preload.cjs", "the independent diagnostics-channel tracer under test"),
], lib=False)
