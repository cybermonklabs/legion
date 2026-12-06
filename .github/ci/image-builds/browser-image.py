# The entries for .github/workflows/browser-image.yaml in the tables that
# .github/scripts/check-image-trigger-paths.sh reads from every file of this directory; the
# checker's comment above each table says what an entry of it means. This workflow has entries in
# COMPUTED_BUILD_INPUTS alone, and none in NOT_A_BUILD_STEPS or BUILD_PLUMBING_STEPS, which are
# left out.
COMPUTED_BUILD_INPUTS: list[tuple[str, str, str, str]] = [
    # (workflow file, job id, the path, the argument for it)
    (
        ".github/workflows/browser-image.yaml",
        "build",
        ".github/scripts/ci_images.py",
        "that job's build step writes one label, "
        "legion.browser-image.source-sha256=<the row step's `source` output>, and the row "
        "step computes that output with this file's recipe_sha256, so this file's bytes "
        "decide a label of the image the build makes as surely as a `RUN` line does. A change "
        "here that main's publisher did not build from would leave the pinned image carrying a "
        "hash this file no longer computes, which rule 10 of .github/scripts/check-ci-images.sh "
        "refuses, so the build the publisher's trigger starts is the only way the row can move "
        "onto an image that gate admits.",
    ),
    (
        ".github/workflows/browser-image.yaml",
        "build",
        ".github/scripts/browser-image.sh",
        "recipe_sha256 hashes this shared candidate/probe helper into the image label; "
        "the workflow and //:browser_image both probe the loaded image through it.",
    ),
]
