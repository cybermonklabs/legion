# Actual curl retries, transport failures, redirect refusal and transparent stdio.
GATE = harness("api_record_curl_test", "Test curl request recording through the unix socket",
        f"{SCRIPTS}/api-record-curl.test.sh", [
    (".github/actions/api-record/**", "the harness runs the real-client Node tests against the shared recorder and forwarder"),
    (f"{SCRIPTS}/gh-read.sh", "each actual curl request enters through gh_read_curl"),
])
