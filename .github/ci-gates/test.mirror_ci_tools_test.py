# The mirror_ci_tools_test filter's gate: what job test reads. The harness pushes with the real
# ORAS the two steps before it prepare, so what decides that ORAS is read here too.
ORAS_INSTALL = "Install ORAS, jv and Conftest for the tool copy filler's and the tool manifest check's harnesses"
ORAS_PATH = "Put ORAS on PATH for the tool copy filler's harness"
GATE = harness("mirror_ci_tools_test", "Test the tool copy filler", f"{SCRIPTS}/mirror-ci-tools.test.sh", [
    (f"{SCRIPTS}/mirror-ci-tools.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools.sh", "`.github/scripts/mirror-ci-tools.test.sh#fixture` symlinks in the fetch helper the filler sources, "
                               f"and {at('test', ORAS_INSTALL)} sources it to read the ORAS row"),
    (".github/actions/install-mise/**", f"{at('test', ORAS_INSTALL)} installs the ORAS the harness pushes with"),
    (".github/ci-tools.yaml", f"{at('test', ORAS_INSTALL)} reads this machine's tool rows, ORAS's among them"),
    ("mise.toml", f"{at('test', ORAS_INSTALL)} installs ORAS at the version this file pins, and "
                  f"{at('test', ORAS_PATH)} asks mise where that version is"),
    ("mise.lock", f"{at('test', ORAS_INSTALL)} fetches the url the lock holds for ORAS and holds it to the lock's checksum"),
])
