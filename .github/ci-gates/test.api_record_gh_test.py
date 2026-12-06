# The API recorder's Node checks and runner-gh harness, in CI's test job.
GATE = harness("api_record_gh_test", "Test gh request recording through the unix socket",
        f"{SCRIPTS}/api-record-gh.test.sh", [
    (".github/actions/api-record/**", "the harness opens the real recorder and runs its Node tests and wire fixtures"),
    (f"{SCRIPTS}/api-trace-tap.cjs", "the recorder integration tests run the independent tap"),
    (f"{SCRIPTS}/api-record-proof.cjs", "the numeric-repository pagination regression runs its exact-three tap/producer comparison"),
    (f"{SCRIPTS}/gh-read.sh", "the retry case takes each attempt through gh_read"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "the local GitHub stand-in the runner's plain gh calls"),
])
