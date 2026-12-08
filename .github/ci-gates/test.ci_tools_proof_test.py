# The ci_tools_proof_test filter's gate: what job test reads.
GATE = harness("ci_tools_proof_test", "Test the tool fallback rig", f"{SCRIPTS}/ci-tools-proof.test.sh", [
    (f"{SCRIPTS}/ci-tools-proof.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools.sh", "the rig and the extracted install-mise tool step source the fetch helper"),
    (".github/actions/install-mise/**", f"the native mise cases execute its tool step, and {at('test', TEST_TOOLS_INSTALL_STEP)} prepares the real mise they run"),
    (".github/ci-tools.yaml", "the inventory cases read the manifest, disposable_tree copies its rows, and "
                              f"{at('test', TEST_TOOLS_INSTALL_STEP)} reads this machine's mise and tool rows"),
    ("mise.toml", f"{at('test', TEST_TOOLS_INSTALL_STEP)} runs mise inside the checkout, where it reads the root file"),
    ("mise.lock", "the inventory and disposable-tree cases read the actual lock, and "
                  f"{at('test', TEST_TOOLS_INSTALL_STEP)} holds its tool downloads to the lock's checksums"),
    (".github/actions/install-model-tools/**", "the pairing-refusal control runs the actual installer in a disposable checkout"),
    ("rules/conftest/quint-pairing/**", "the pairing-refusal fixture copies the actual native policy evaluated by the installer"),
    (f"{SCRIPTS}/mirror-ci-tools.sh", "the named registry case drives the real copier; the roundtrip argument cases substitute only a local copier stand-in"),
])
