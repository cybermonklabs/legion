# The ci_tools_proof_test filter's gate: what job test reads.
GATE = harness("ci_tools_proof_test", "Test the tool fallback rig", f"{SCRIPTS}/ci-tools-proof.test.sh", [
    (f"{SCRIPTS}/ci-tools-proof.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools.sh", "`.github/scripts/ci-tools-proof.sh#ci_tools_field` and `.github/scripts/ci-tools-proof.sh#ci_tools_verify` sources the fetch helper for those, so every case of the harness reads it"),
    (".github/ci-tools.yaml", "`.github/scripts/ci-tools-proof.sh#inventory_facts` reads the actual manifest for the inventory "
                              "cases, and `.github/scripts/ci-tools-proof.test.sh#disposable_tree` copies its rows into each "
                              "disposable tree"),
    ("mise.lock", "`.github/scripts/ci-tools-proof.sh#inventory_facts` reads the lock beside the manifest to place the "
                  "rows .github/actions/install-mise installs, and `.github/scripts/ci-tools-proof.test.sh#disposable_tree` "
                  "copies the actual lock into each disposable tree"),
    (".github/actions/install-model-tools/install.sh", "the pairing-refusal control runs the actual installer in a disposable checkout"),
    (f"{SCRIPTS}/mirror-ci-tools.sh", "the named registry case drives the real copier; the roundtrip argument cases substitute only a local copier stand-in"),
])
