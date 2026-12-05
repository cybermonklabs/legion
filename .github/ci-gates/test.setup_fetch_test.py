# The setup_fetch_test filter's gate: what job test reads.
GATE = harness("setup_fetch_test", "Test the setup fetches", f"{SCRIPTS}/setup-fetch.test.sh", [
    (f"{SCRIPTS}/install-omp.sh", "tested by the install-omp cases"),
    (f"{SCRIPTS}/install-pgdg-key.sh", "tested by the PostgreSQL signing key cases"),
    (f"{SCRIPTS}/ci-tools.sh", "install-omp.sh and install-pgdg-key.sh source it for ci_tools_curl and its URL seams"),
    (f"{SCRIPTS}/gh-read.sh", "shared retry ladder for setup fetch harnesses"),
    (f"{SCRIPTS}/setup-fetch-stand-in.py", "the local HTTP stand-in server setup-fetch.test.sh starts"),
    (f"{SCRIPTS}/testdata/setup-fetch/**", "captured skopeo and buildx stderr fixtures replayed by the push and index step cases"),
    (".github/workflows/image-candidate.yaml", "setup-fetch.test.sh extracts and runs listener's 'Push the candidate' step text"),
    (".github/workflows/release-envoy-listener.yaml", "setup-fetch.test.sh extracts and runs docker_push, merge_window_push, image_index and merge_window_index step text"),
])
