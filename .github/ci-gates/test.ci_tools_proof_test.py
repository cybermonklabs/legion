# The ci_tools_proof_test filter's gate: what job test reads.
GATE = harness("ci_tools_proof_test", "Test the tool fallback rig", f"{SCRIPTS}/ci-tools-proof.test.sh", [
    (f"{SCRIPTS}/ci-tools-proof.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools.sh", "the rig and the extracted install-mise tool step source the fetch helper"),
    (f"{SCRIPTS}/tool-fallback-installed-versions.sh", "the installed-observer case links it into its fixture "
                                                        "checkout and runs it on the tools real mise linked there"),
    (f"{SCRIPTS}/tool-fallback-final-state.sh", "the installed-observer case runs it on those linked tools, "
                                                 "with a dangling bunx and with a missing tool"),
    (".github/actions/install-mise/**", f"the native mise cases execute its tool step, the selected-preparation cases its row step too, and {at('test', TEST_TOOLS_INSTALL_STEP)} prepares the real mise they run and the Conftest and jv the rig finds through mise"),
    (f"{SCRIPTS}/ci_router_outputs.py", "`.github/scripts/ci-tools-proof.test.sh#from ci_router_outputs import Evaluator` "
                                        "evaluates the lint job's install-mise `tools:` value and the action's tool-step `if:` "
                                        "for the selected-preparation cases"),
    (f"{SCRIPTS}/ci_ok_classes.py", "`.github/scripts/ci_router_outputs.py#ci_ok_classes`: the module the selected-preparation "
                                    "cases import imports it at its top level"),
    (".github/workflows/ci-job-lint.yaml", "`.github/scripts/ci-tools-proof.test.sh#lint_tools` reads the `tools:` value of the "
                                           "lint job's install-mise step, and `.github/scripts/ci-tools-proof.test.sh#lint_env` "
                                           "the settings of its lint step, which the lint startup cases run under"),
    (".github/ci-tools.yaml", "the inventory cases read the manifest, disposable_tree copies its rows, and "
                              f"{at('test', TEST_TOOLS_INSTALL_STEP)} reads this machine's mise and tool rows"),
    ("mise.toml", f"{at('test', TEST_TOOLS_INSTALL_STEP)} runs mise inside the checkout, where it reads the root file"),
    ("mise.lock", "the inventory and disposable-tree cases read the actual lock, and "
                  f"{at('test', TEST_TOOLS_INSTALL_STEP)} holds its tool downloads to the lock's checksums"),
    (".github/actions/install-model-tools/**", "the pairing-refusal control runs the actual installer in a disposable checkout"),
    ("rules/conftest/quint-pairing/**", "the pairing-refusal fixture copies the actual native policy evaluated by the installer"),
    ("rules/conftest/tool-pins/**", "the lint startup cases run `mise run check:tool-pins`, which evaluates this "
                                    "policy over the checkout's mise.toml and mise.lock"),
    (f"{SCRIPTS}/mirror-ci-tools.sh", "the named registry case drives the real copier; the roundtrip argument cases substitute only a local copier stand-in"),
])
