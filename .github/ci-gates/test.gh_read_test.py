# The gh_read_test filter's gate: what job test reads.
GATE = harness("gh_read_test", "Test the wait for a spent API budget and the retry ladder (a stand-in GitHub)",
        f"{SCRIPTS}/gh-read.test.sh", [
    (f"{SCRIPTS}/gh-read.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read-stand-in.py", "the stand-in GitHub gh-read.test.sh starts, which every case calls"),
    (".github/actions/api-record/*.cjs", "the recorder cases open and close the actual recorder"),
    (".github/actions/api-record/bin/gh", "the recorder's gh wrapper routes those cases through its socket"),
])
