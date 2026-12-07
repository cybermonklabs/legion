# main's #3179 gave the gate rule 3's own-repository test: it runs .github/scripts/repo-paths.sh
# for this repository's addresses, so that script is a second subject of this step. The harness
# runs the whole gate - its collector, its schema and its policy - with the real jv and Conftest
# the two steps before it prepare, so what decides those two is read here too.
TOOLS_INSTALL = "Install ORAS, jv and Conftest for the tool copy filler's and the tool manifest check's harnesses"
TOOLS_PATH = "Put jv and Conftest on PATH for the tool manifest check's harness"
GATE = harness("check_ci_tools_test", "Test the tool manifest check", f"{SCRIPTS}/check-ci-tools.test.sh", [
    (f"{SCRIPTS}/check-ci-tools.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools-input.py", "`.github/scripts/check-ci-tools.sh#COLLECTOR` runs it to collect the gate's inputs, and "
                                     "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    (".github/ci-tools.schema.json", "`.github/scripts/check-ci-tools.sh#SCHEMA` is what jv holds the manifest's view to, and "
                                     "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    ("rules/conftest/ci-tools/**", "`.github/scripts/check-ci-tools.sh#POLICY` is the policy Conftest evaluates, and "
                                   "`.github/scripts/check-ci-tools.test.sh#fixture` links that directory into every fixture"),
    (f"{SCRIPTS}/repo-paths.sh", "`.github/scripts/check-ci-tools.sh#REPO_PATHS` runs it in bash for plugin_download_url, and "
                                 "`.github/scripts/check-ci-tools.test.sh#fixture` links it into every fixture"),
    (f"{SCRIPTS}/ci-tools.sh", "the checker and installer read the Quint release pairing through this helper, and "
                               f"{at('test', TOOLS_INSTALL)} sources it to read the tool rows"),
    (".github/actions/install-model-tools/install.sh", "the installer cases check its prerequisite and host refusals"),
    (".github/actions/install-mise/**", f"{at('test', TOOLS_INSTALL)} installs the jv and the Conftest the gate under test runs"),
    (".github/ci-tools.yaml", f"{at('test', TOOLS_INSTALL)} reads this machine's tool rows, jv's and Conftest's among them"),
    ("mise.toml", f"{at('test', TOOLS_INSTALL)} installs jv and Conftest at the versions this file pins, and "
                  f"{at('test', TOOLS_PATH)} asks mise where they are"),
    ("mise.lock", f"{at('test', TOOLS_INSTALL)} fetches the urls the lock holds for jv and Conftest and holds each to the lock's checksum"),
])
