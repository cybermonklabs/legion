# The harness runs the real native gate, schema, input preparation and both policy directories.
# repo-paths supplies the tree's own repository identity. The preceding steps prepare the pinned
# jv and Conftest; installer cases exercise verified prerequisite preparation and shared fetches.
TOOLS_PATH = "Put jv and Conftest on PATH for the tool manifest check's harness"
GATE = harness("check_ci_tools_test", "Test the tool manifest check", f"{SCRIPTS}/check-ci-tools.test.sh", [
    (f"{SCRIPTS}/check-ci-tools.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools-inputs.sh", "`.github/scripts/check-ci-tools.sh#INPUTS` runs it as an independent process, and "
                                      "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    (".github/ci-tools.schema.json", "`.github/scripts/check-ci-tools.sh#SCHEMA` validates the native manifest directly, and "
                                     "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    ("rules/conftest/ci-tools/**", "`.github/scripts/check-ci-tools.sh#POLICY` is the policy Conftest evaluates, and "
                                   "`.github/scripts/check-ci-tools.test.sh#fixture` links that directory into every fixture"),
    ("rules/conftest/quint-pairing/**", "`.github/scripts/check-ci-tools.sh#PAIRING` loads the shared native pairing policy, and "
                                       "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    (f"{SCRIPTS}/repo-paths.sh", "`.github/scripts/ci-tools-inputs.sh` runs it for successful plugin_download_url output, and "
                                 "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    (f"{SCRIPTS}/ci-tools.sh", "the installer and prerequisite cases exercise ci_tools_fetch and ci_tools_verify, and "
                               f"{at('test', TEST_TOOLS_INSTALL_STEP)} sources it to read the tool rows"),
    (".github/actions/install-model-tools/**", "the installer cases check verified preparation, native pairing, outputs and host refusals"),
    (".github/actions/install-mise/**", f"{at('test', TEST_TOOLS_INSTALL_STEP)} installs the jv and the Conftest the gate under test runs"),
    (".github/ci-tools.yaml", f"{at('test', TEST_TOOLS_INSTALL_STEP)} reads this machine's tool rows, jv's and Conftest's among them"),
    ("mise.toml", f"{at('test', TEST_TOOLS_INSTALL_STEP)} installs jv and Conftest at the versions this file pins, and "
                  f"{at('test', TOOLS_PATH)} asks mise where they are"),
    ("mise.lock", f"{at('test', TEST_TOOLS_INSTALL_STEP)} fetches the urls the lock holds for jv and Conftest and holds each to the lock's checksum"),
])
