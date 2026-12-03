# The daemon_boot_test filter's gate: what job test reads.
GATE = harness("daemon_boot_test", "Test the daemon boot selection and result", f"{SCRIPTS}/daemon-boot.test.sh", [
    (f"{SCRIPTS}/daemon-boot.sh", "the script under test"),
    (f"{SCRIPTS}/gh-read.sh", "daemon-boot.sh's select sources it for each GitHub read, which the stub gh answers"),
    (f"{SCRIPTS}/repo-paths.sh", "daemon-boot.sh derives the worker image's repository with it"),
    (".github/daemon-boot-recipe.json", "the cases copy each file it lists into their checkout and compute its digest"),
    (".github/workflows/daemon-boot.yaml", "the cases run its select and result commands"),
    ("packages/daemon/internal/daemon/image_boot_fixture_live_test.go", "a recipe file, which the cases copy and hash"),
    ("packages/envoy/internal/testnats/nats.go", "a recipe file, which the cases copy and hash"),
    ("scripts/e2e/lib/image-boot-agent.py", "a recipe file, which the cases copy, edit and hash"),
    ("scripts/e2e/lib/image-boot-verdict.jq", "a recipe file; the cases run it over their observations, as the result step does"),
    ("scripts/e2e/lib/nats-image.sh", "a recipe file, which the cases copy and hash"),
    ("scripts/e2e/test-daemon-image-boot.sh", "a recipe file, which the cases copy and hash"),
])
