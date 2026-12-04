# The dispatch_browser_shard_record_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_shard_record_test", "Test the browser lane's shard record",
        f"{SCRIPTS}/dispatch-browser-shard-record.test.sh", [
    (f"{SCRIPTS}/dispatch-browser-shard-record.sh", "the script under test"),
])
