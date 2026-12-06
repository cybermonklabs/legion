# The independent head-only HTTP trace, driven through the stand-in GitHub.
GATE = harness("api_trace_tap_test", "Test the independent HTTP API trace (a stand-in GitHub)",
        f"{SCRIPTS}/api-trace-tap.test.sh", [
    (f"{SCRIPTS}/api-trace-tap.cjs", "the independent unix-socket HTTP tap under test"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "the stand-in GitHub every tap case reaches"),
], lib=False)
