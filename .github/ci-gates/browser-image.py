PINNED_IMAGE_GATES: list[tuple[str, str, str, str]] = [
    # (workflow file, job id, the gate term's exact text, the argument for it)
    (
        ".github/workflows/browser-image.yaml",
        "build",
        "steps.decide.outputs.publish == 'true'",
        "that job's decide step reads the image at the digest .github/ci-images.yaml's row "
        "pins and compares its legion.browser-image.source-sha256 label with the sha256 of "
        "this build's whole recipe as this tree holds it — every file of the build context "
        "directory .github/docker and .github/workflows/browser-image.yaml itself, hashed by "
        ".github/scripts/ci_images.py's recipe_sha256 — and the term is false only where the "
        "two are equal, that is, only where the package already serves, under the digest every "
        "consumer pins, an image built from this very recipe. Every path ci.yaml's "
        "`browser_image` filter selects that can change the image's bytes is therefore inside "
        "what the term reads: the filter names .github/docker/**, which is the context "
        "directory, and .github/workflows/browser-image.yaml, which holds the build step, its "
        "`labels:`, `outputs:`, `platforms:`, `provenance:` and build-args and the pins of the "
        "action and of the BuildKit image it runs in. Two more of its paths decide whether "
        "this job runs and reach nothing the build receives: .github/workflows/ci.yaml, which "
        "holds the job's `if:` and hands it one input, ci-ok-changes, which reaches the ci-ok "
        "report, and .github/ci-gates/browser-image.py, the file the filter is kept in. What the "
        "trigger exists to guarantee, that a change "
        "to a build input produces the image the row pins, is therefore already true wherever "
        "the build is skipped, and this gate cannot hide a changed input, because the hash of "
        "every input is the thing it reads. The other half of the argument is rule 10 of "
        ".github/scripts/check-ci-images.sh: it refuses a `built:` row whose published image "
        "carries any other sha256 than the tree's recipe, so a head whose recipe moved while "
        "its build was skipped — a read of the registry that answered wrongly, say — is "
        "refused by that gate rather than merging quietly. Any failure of that read leaves "
        "the term true and the build runs.",
    ),
]

COMPUTED_BUILD_INPUTS: list[tuple[str, str, str, str]] = [
    (
        ".github/workflows/browser-image.yaml",
        "build",
        ".github/scripts/ci_images.py",
        "that job's build step writes one label, "
        "legion.browser-image.source-sha256=<the row step's `source` output>, and the row "
        "step computes that output with this file's recipe_sha256, so this file's bytes "
        "decide a label of the image the build pushes as surely as a `RUN` line does. They "
        "decide the publish gate too: the decide step compares that same hash with the label "
        "the package serves. A change here that no build followed would leave the published "
        "image carrying a hash this file no longer computes, which rule 10 of "
        ".github/scripts/check-ci-images.sh refuses, so the build this trigger starts is the "
        "only way the row can move onto an image that gate admits.",
    ),
]

# The browser_image filter, kept by hand: gates browser-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads.
EXCLUDED = excluded('browser_image', "gates browser-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads", [
    '.github/workflows/ci.yaml',
    '.github/workflows/ci-job-ci-filters.yaml',
    '.github/ci-gates/browser-image.py',
    '.github/workflows/browser-image.yaml',
    '.github/docker/**',
    '.github/scripts/ci_images.py',
])
