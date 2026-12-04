# The cache_superseded_test filter's gate: what job test reads.
GATE = harness("cache_superseded_test", "Test superseded cache cleanup", f"{SCRIPTS}/cache-superseded.test.sh", [
    (f"{SCRIPTS}/cache-superseded.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "the script under test sources it for GitHub calls"),
])
