# The ci-images job: the image copy (three parts), the package mode of the image gate, which reads
# ghcr.io, and the tool copy (three parts per machine), which fills the second source of every tool
# install. These are the files that decide what those steps do. The image gate's tree mode is a
# step of lint, which runs on every change, and no filter gates it.
IMAGE_COPIES = ", ".join(at("ci-images", step) for step in COPY_STEPS)
TOOL_COPIES = ", ".join(at("ci-images", step) for step in TOOL_COPY_STEPS)

GATE = gate("ci_images", "ci-images", reads=reads(
    (".github/ci-images.yaml", f"{IMAGE_COPIES} copy the rows it holds, each its part, and "
                               f"{at('ci-images', PACKAGE_STEP)} reads each row's digest"),
    (".github/scripts/mirror-ci-images.sh", f"{IMAGE_COPIES} run it"),
    (".github/scripts/check-ci-images.sh", f"{at('ci-images', PACKAGE_STEP)} runs it"),
    (".github/scripts/ci_images.py", "every reader of a row goes through it, the part split and "
                                     "the recipe hash rule 10 compares among them"),
    (".github/docker/**", f"{at('ci-images', PACKAGE_STEP)} hashes every file of the build "
                          f"context, which is this directory, and refuses the built row whose "
                          f"published image carries another recipe's sha256 in its "
                          f"legion.browser-image.source-sha256 label"),
    (".github/workflows/ci-image-build.yaml", f"part of every built image's recipe: "
                                             f"{at('ci-images', PACKAGE_STEP)} hashes this file "
                                             f"too, since its labels, outputs, platforms and "
                                             f"action pins decide the bytes the build pushes"),
    (".github/pgvector-textsearch/**", f"{at('ci-images', PACKAGE_STEP)} hashes the pgvector-textsearch build context"),
    (".github/ci-tools.yaml", f"{TOOL_COPIES} "
                              "fill the copy of every ghcr-mirror row it holds, each its part of one machine"),
    (".github/scripts/mirror-ci-tools.sh", f"{TOOL_COPIES} run it"),
    (".github/scripts/ci-tools.sh", f"{TOOL_COPIES}: "
                                    "the filler reads a row's fields, its machine, its part and its seams the way that "
                                    "helper does, and the copy it fills is what the "
                                    "helper then reads"),
    (".github/actions/install-crane/**", at("ci-images", "./.github/actions/install-crane")),
    *ci_retry(f"{IMAGE_COPIES}: mirror-ci-images.sh sources it for every registry read that has to succeed, "
              f"and {at('ci-images', PACKAGE_STEP)}'s check-ci-images.sh reads crane's permanent registry codes from it"),
))
