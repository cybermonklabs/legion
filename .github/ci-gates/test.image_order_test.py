# The image_order_test filter's gate: what job test reads. The harness sources no
# test-lib.sh and builds its own scratch repository.
GATE = harness("image_order_test", "Test the worker image's contract order step (a scratch repository)",
        f"{SCRIPTS}/worker-image-contract-order.test.sh", [
    (".github/workflows/worker-image.yaml",
     "the workflow whose build job's contract_order step the harness reads out and runs"),
    (f"{SCRIPTS}/gh-read.sh", "the contract_order step fetches the history through its gh_read, and the harness puts "
                              "this copy in each scratch checkout it runs the step in"),
], lib=False)
