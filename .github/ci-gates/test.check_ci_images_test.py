# The check_ci_images_test filter's gate: what job test reads.
GATE = harness("check_ci_images_test", "Test the CI image check", f"{SCRIPTS}/check-ci-images.test.sh", [
    (f"{SCRIPTS}/check-ci-images.sh", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the path model its sweep walks the tree with"),
    (f"{SCRIPTS}/ci_images.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the reference grammar it reads a reference with"),
    (f"{SCRIPTS}/mirror-ci-images.sh", "its \"rule 11 and pin-built ask gh the same question\" case symlinks it into that case's fixture and runs its pin-built, whose gh call that case holds rule 11's call to"),
    (".github/ci-images.yaml", "its last case runs the package mode over this repository's own rows"),
])
