# The ci_tools_proof_test filter's gate: what job test reads.
GATE = harness("ci_tools_proof_test", "Test the tool fallback rig", f"{SCRIPTS}/ci-tools-proof.test.sh", [
    (f"{SCRIPTS}/ci-tools-proof.sh", "the script under test"),
    (f"{SCRIPTS}/ci-tools.sh", "`.github/scripts/ci-tools-proof.sh#ci_tools_field` and `.github/scripts/ci-tools-proof.sh#ci_tools_verify` sources the fetch helper for those, so every case of the harness reads it"),
    (f"{SCRIPTS}/url-fetch.sh", "`.github/scripts/ci-tools.sh#url-fetch.sh` sources it, and the stand-in curl cases run "
                                "the ci_tools_curl and ci_tools__curl_held it holds"),
    (f"{SCRIPTS}/tool-fallback-nowhere-controls.sh", "its control cases run it, which reads each install's bound through `.github/scripts/ci-tools-proof.sh#install_bound`"),
])
