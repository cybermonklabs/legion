# The test_fence_test filter's gate: what job test reads.
GATE = harness("test_fence_test", "Test the test-process fence", f"{SCRIPTS}/test-fence.test.sh", [
    (f"{SCRIPTS}/test-fence.sh", "the script under test"),
], lib=False)
