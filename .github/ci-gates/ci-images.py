# The ci-images job copies images and tools, checks the image package and proves an owned
# tool layer through the actual registry route. The image gate's tree mode is a lint step.
GATE = gate("ci_images", "ci-images", reads=reads(
    (".github/ci-images.yaml", f"{at('ci-images', COPY_STEP)} copies the rows it holds, and "
                               f"{at('ci-images', PACKAGE_STEP)} reads each row's digest"),
    (".github/scripts/mirror-ci-images.sh", f"{at('ci-images', COPY_STEP)} runs it"),
    (".github/scripts/check-ci-images.sh", f"{at('ci-images', PACKAGE_STEP)} runs it"),
    (".github/scripts/ci_images.py", "every reader of a row goes through it, the recipe hash "
                                     "rule 10 compares among them"),
    (".github/docker/**", f"{at('ci-images', PACKAGE_STEP)} hashes every file of the build "
                          f"context, which is this directory, and refuses the built row whose "
                          f"published image carries another recipe's sha256 in its "
                          f"legion.browser-image.source-sha256 label"),
    (".github/workflows/ci-image-build.yaml", f"part of every built image's recipe: "
                                             f"{at('ci-images', PACKAGE_STEP)} hashes this file "
                                             f"too, since its labels, outputs, platforms and "
                                             f"action pins decide the bytes the build pushes"),
    (".github/pgvector-textsearch/**", f"{at('ci-images', PACKAGE_STEP)} hashes the pgvector-textsearch build context"),
    (".github/ci-tools.yaml", f"{at('ci-images', TOOL_COPY_STEP)} fills the copy of every ghcr-mirror row it holds"),
    (".github/scripts/mirror-ci-tools.sh", f"{at('ci-images', TOOL_COPY_STEP)} runs it"),
    (".github/scripts/ci-tools.sh", f"{at('ci-images', TOOL_COPY_STEP)}: the filler reads a row's fields and "
                                    "its seams the way that helper does, and the copy it fills is what the "
                                    "helper then reads"),
    (".github/scripts/ci-tools-proof.sh", f"{at('ci-images', TOOL_ROUNDTRIP_STEP)} runs its registry-roundtrip verb"),
    (EDITED_MIGRATIONS_BASE, f"{at('ci-images', TOOL_ROUNDTRIP_STEP)} obtains the base consumer through this helper"),
    (".github/scripts/fetch-depth-if-shallow.sh", f"{at('ci-images', TOOL_ROUNDTRIP_STEP)}: the comparison-base helper fetches only the history it needs"),
    (".github/actions/install-crane/**", at("ci-images", "./.github/actions/install-crane")),
))
