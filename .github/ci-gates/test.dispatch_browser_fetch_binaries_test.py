# The dispatch_browser_fetch_binaries_test filter's gate: what job test reads.
GATE = harness("dispatch_browser_fetch_binaries_test", "Test the browser lane's second read of its binaries (a stand-in GitHub)",
        f"{SCRIPTS}/dispatch-browser-fetch-binaries.test.sh", [
    (f"{SCRIPTS}/dispatch-browser-fetch-artifact.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "the artifact list and archive reads use gh_read_curl"),
    (".github/actions/api-record/*.cjs", "the recorder-enabled cases compare the actual socket recorder with the upstream trace"),
    (".github/actions/api-record/bin/gh", "openJob copies the recorder's wrapper before it marks the test job ready"),
])
