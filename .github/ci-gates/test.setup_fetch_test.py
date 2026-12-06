# The setup_fetch_test filter's gate: what job test reads.
GATE = harness("setup_fetch_test", "Test the setup fetches", f"{SCRIPTS}/setup-fetch.test.sh", [
    (f"{SCRIPTS}/install-omp.sh", "tested by the install-omp cases"),
    (f"{SCRIPTS}/install-pgdg-key.sh", "tested by the PostgreSQL signing key cases"),
    (f"{SCRIPTS}/pull-test-images.sh", "tested by the image pull cases"),
    (f"{SCRIPTS}/install-noble-packages.sh", "tested by the zsh and tmux cases, which run a copy of it with the pool's digests as its pins"),
    (f"{SCRIPTS}/install-frozen-bun.sh", "tested by the frozen install cases, under a stand-in bun"),
    (f"{SCRIPTS}/first-try-cut.sh", "tested by the first-try-cut.sh cases, against a stand-in runner"),
    (f"{SCRIPTS}/dispatch-browser-fetch-artifact.sh", "the dashboard's second read, which the guard case runs after a cut and holds to zero requests after an answer"),
    (f"{SCRIPTS}/ci-tools.sh", "install-omp.sh, install-pgdg-key.sh and install-noble-packages.sh source it for ci_tools_curl and its URL seams"),
    (f"{SCRIPTS}/url-fetch.sh", "`.github/scripts/ci-tools.sh#url-fetch.sh` and "
                                "`.github/scripts/dispatch-browser-fetch-artifact.sh#url-fetch.sh` source it, so the "
                                "install cases' fetches and the dashboard's second read take its retry ladder"),
    (f"{SCRIPTS}/gh-read.sh", "browser-image.yaml's record step, which the record cases run, sources it for registry_read"),
    (f"{SCRIPTS}/ci_images.py", "browser-image.yaml's record step, which the record cases run, derives the tag with its row_tag"),
    (f"{SCRIPTS}/setup-fetch-stand-in.py", "the local HTTP stand-in server setup-fetch.test.sh starts"),
    (f"{SCRIPTS}/testdata/setup-fetch/**", "captured skopeo, buildx, crane, Docker and Bun stderr fixtures replayed by the push, index, record, image pull and frozen install cases"),
    (".github/workflows/image-candidate.yaml", "setup-fetch.test.sh extracts and runs listener's 'Push the candidate' step text, and reads its download step's merge-multiple to lay out the archives as the action does"),
    (".github/workflows/release-envoy-listener.yaml", "setup-fetch.test.sh extracts and runs docker_push, merge_window_push, image_index and merge_window_index step text"),
    (".github/workflows/browser-image.yaml", "setup-fetch.test.sh extracts and runs the build job's record step"),
    (".github/workflows/dispatch-browser.yaml", "setup-fetch.test.sh extracts and runs the shard job's two guard steps and the dashboard's second read, and reads that read's if:"),
])
