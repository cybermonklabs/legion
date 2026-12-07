# The check_ci_images_test filter's gate: what job test reads.
GATE = harness("check_ci_images_test", "Test the CI image check", f"{SCRIPTS}/check-ci-images.test.sh", [
    (f"{SCRIPTS}/check-ci-images.sh", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the path model its sweep walks the tree with"),
    (f"{SCRIPTS}/ci_images.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the reference grammar it reads a reference with"),
    (f"{SCRIPTS}/ci-retry.sh", "the fixture links it in, and the package mode reads crane's permanent registry codes from it"),
    (f"{SCRIPTS}/testdata/permanent-answers/crane-*", "the crane cases replay crane's captured answers from this directory"),
    (".github/ci-images.yaml", "its last case runs the package mode over this repository's own rows"),
])
