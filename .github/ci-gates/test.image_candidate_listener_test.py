# The image_candidate_listener_test filter's gate: what job test reads.
GATE = harness("image_candidate_listener_test", "Test the image candidate's inline archive reads (a stand-in GitHub)",
        f"{SCRIPTS}/image-candidate-listener.test.sh", [
    (".github/workflows/image-candidate.yaml", "the harness runs the run: text of its listener job's step Fetch the run's archives"),
    (".github/actions/api-record/testdata/canonical/*", "the harness's digest case reads the fixed oracle vectors retained by contract v8"),
])
