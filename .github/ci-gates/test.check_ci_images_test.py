# The check_ci_images_test filter's gate: what job test reads.
GATE = harness("check_ci_images_test", "Test the CI image check", f"{SCRIPTS}/check-ci-images.test.sh", [
    (f"{SCRIPTS}/check-ci-images.sh", "the script under test"),
    (f"{SCRIPTS}/workflow_paths.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the path model its sweep walks the tree with"),
    (f"{SCRIPTS}/ci_images.py", "`.github/scripts/check-ci-images.test.sh#fixture` symlinks in the reference grammar it reads a reference with, and the row-step cases run it as a program, as the staged run reader and from the built tree"),
    (f"{SCRIPTS}/testdata/ci-image-row/**", "the row-step cases stage the captured reader with no command line as the reader the row step runs"),
    (f"{SCRIPTS}/ci_router_outputs.py", "the row-step cases reuse its expression evaluator for the actual image matrix and publication conditions"),
    (f"{SCRIPTS}/ci_ok_classes.py", "ci_router_outputs.py imports this module when the harness loads its evaluator"),
    (".github/ci-images.yaml", "its last case runs the package mode over this repository's own rows"),
    (".github/workflows/ci-image-build.yaml", "the real-tree case hashes the shared publishing workflow, and the row-step cases run its row, decide and record steps and evaluate its job conditions, platform matrix and dispatch defaults"),
    (".github/docker/**", "the real-tree case hashes the browser build context"),
    (".github/pgvector-textsearch/**", "the real-tree case hashes this context when the pgvector-textsearch row is present"),
])
