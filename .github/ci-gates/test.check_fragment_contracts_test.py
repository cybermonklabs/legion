# The check_fragment_contracts_test filter's gate: what job test reads. The harness builds its own
# miniature upstream and a blobless clone of it, so it reads no history of the checkout.
GATE = harness("check_fragment_contracts_test", "Test the fragment contract number audit",
        f"{SCRIPTS}/check-fragment-contracts.test.sh", [
    (f"{SCRIPTS}/check-fragment-contracts.sh", "the script under test, which the harness links into its fixture clones"),
])
