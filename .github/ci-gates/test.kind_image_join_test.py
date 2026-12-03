# The kind_image_join_test filter's gate: what job test reads.
GATE = harness("kind_image_join_test", "Test the worker image's join", f"{SCRIPTS}/kind-image-join.test.sh", [
    (f"{SCRIPTS}/kind-image-join.sh", "the script under test"),
])
