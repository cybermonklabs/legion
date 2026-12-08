# The entries for .github/workflows/worker-image.yaml in the tables that
# .github/scripts/check-image-trigger-paths.sh reads from every file of this directory; the
# checker's comment above each table says what an entry of it means. This workflow has entries in
# COMPUTED_BUILD_INPUTS and BUILD_PLUMBING_STEPS, and none in NOT_A_BUILD_STEPS, which is left out.
COMPUTED_BUILD_INPUTS: list[tuple[str, str, str, str]] = [
    # (workflow file, job id, the path, the argument for it)
    (
        ".github/workflows/worker-image.yaml",
        "build",
        "scripts/daemon-contract-order.sh",
        "that job's contract_order step runs this file over the built commit's history and "
        "hands what it prints to the build as LEGION_CONTRACT_ORDER, which the Dockerfile's go "
        "stage links into `legion` as api.contractOrder, the order the daemon numbers its "
        "contract entries in. So this file's bytes decide the binary the image ships as surely "
        "as a COPY of it would, while the Docker build itself never reads it: .dockerignore "
        "leaves out the .git it reads.",
    ),
    # The files bazel-pins reads and the code that turns them into the build's arguments.
    *(
        (
            ".github/workflows/worker-image.yaml",
            "build",
            path,
            "that job's pins step runs `bazel-pins build-args` and hands each NAME=value line it "
            "prints to the build as a build argument: the pins the image shares with CI, which "
            "worker.Dockerfile declares with no default. "
            f"{what} So this file's bytes decide the tools the image ships as surely as a COPY "
            "of it would, while the Docker build itself never reads it.",
        )
        for path, what in (
            (".github/ci-tools.yaml", "This file holds the rows each pin's version, address and digest are read from."),
            ("go.work", "This file's go line is the image's GO_VERSION."),
            ("MODULE.bazel.lock", "This file's Go SDK entry holds the digest of that release's linux/amd64 archive, the image's GO_SHA256."),
            ("tools/bazelci/cmd/bazel-pins/main.go", "This file is the command the step runs."),
            ("tools/bazelci/pins/rows.go", "This file reads the rows."),
            ("tools/bazelci/pins/buildargs.go", "This file says which value each argument takes."),
            ("tools/bazelci/pins/inventory.go", "This file names the files the pins are read from."),
        )
    ),
]

BUILD_PLUMBING_STEPS: list[tuple[str, str, str, tuple[str, ...], str]] = [
    # (workflow file, job id, step id, the step's exact commands, why it is the build's plumbing)
    (
        ".github/workflows/worker-image.yaml", "build", "image",
        (
            'image=$(.github/scripts/repo-paths.sh worker_image)',
            'echo "IMAGE=$image" >> "$GITHUB_ENV"',
        ),
        "derives the repository this build pushes to and hands it to the build and push steps "
        "through $GITHUB_ENV; .github/scripts/repo-paths.sh is the one file of the tree it "
        "reads, which the job's own step target holds and the image target's data do not, so "
        "the step justifies no breadth of the trigger",
    ),
    (
        ".github/workflows/worker-image.yaml", "build", "meta",
        (
            'short="${BUILT_SHA::12}"',
            'version_label="sha-$short"',
            'if [ "$GITHUB_REF" = "refs/heads/main" ] && [ -n "$LEGION_VERSION" ]; then',
            'version_label="$LEGION_VERSION"',
            'fi',
            '{',
            'echo "built_sha=$BUILT_SHA"',
            'echo "version_label=$version_label"',
            'echo "tags=${IMAGE}:sha-${short}"',
            '} >> "$GITHUB_OUTPUT"',
        ),
        "computes the image's tags and labels from the built commit and the caller's "
        "legion_version input, and writes them to $GITHUB_OUTPUT for the push: it reads the "
        "event context and no file at all",
    ),
    (
        ".github/workflows/worker-image.yaml", "build", "record",
        (
            'test -n "$DIGEST"',
            'REF="${IMAGE}@${DIGEST}"',
            '{',
            'echo "image=$IMAGE"',
            'echo "digest=$DIGEST"',
            'echo "ref=$REF"',
            '} >> "$GITHUB_OUTPUT"',
            '{',
            'echo "### Worker image"',
            'echo',
            'echo "\\`$REF\\`"',
            'echo',
            'echo "Tag: \\`$TAG\\`"',
            'echo',
            'echo "Pin \\`runtime.kubernetes.image\\` to the digest reference above; the daemon refuses a tag."',
            '} >> "$GITHUB_STEP_SUMMARY"',
        ),
        "publishes what the push produced — the digest the build step output, as this job's "
        "outputs and as the run's summary: it reads earlier steps' outputs and no file at all",
    ),
    (
        ".github/workflows/worker-image.yaml", "build", "contract_order",
        (
            "if grep -Eq '^const DaemonAPIVersion = [0-9]+$' packages/daemon/internal/api/version.go; then",
            'echo "stamp=" >> "$GITHUB_OUTPUT"',
            'exit 0',
            'fi',
            'git fetch --filter=blob:none --unshallow origin "$BUILT_SHA" refs/heads/main:refs/remotes/origin/main',
            'stamp=$(bash scripts/daemon-contract-order.sh --stamp "$BUILT_SHA")',
            'if [ -z "$stamp" ]; then',
            'echo "::error::scripts/daemon-contract-order.sh printed no stamp for $BUILT_SHA, whose Dockerfile requires one"',
            'exit 1',
            'fi',
            'echo "stamp=$stamp" >> "$GITHUB_OUTPUT"',
        ),
        "writes an empty stamp for a head from before the cutover to entry files, whose version.go "
        "still declares `const DaemonAPIVersion = <n>` and whose Dockerfile takes no stamp; for any "
        "other head it fetches the built commit's history and main's, with no blob, reads from "
        "them the stamp of the built commit's contract entries, refuses an empty one, and writes "
        "it to $GITHUB_OUTPUT for the build's LEGION_CONTRACT_ORDER argument. Beside "
        "packages/daemon/internal/api/version.go, which the build's context holds, "
        "scripts/daemon-contract-order.sh is the one file of the tree it reads, which "
        "COMPUTED_BUILD_INPUTS holds the trigger to",
    ),
    (
        ".github/workflows/worker-image.yaml", "build", "pins",
        (
            'args=$(GOWORK=off go run -C tools ./bazelci/cmd/bazel-pins build-args -root ..)',
            '{',
            "echo 'args<<PINS'",
            'echo "${args//--build-arg /}"',
            "echo 'PINS'",
            '} >> "$GITHUB_OUTPUT"',
        ),
        "runs bazel-pins, which prints the pins the image shares with CI from the files they live "
        "in, and writes them to $GITHUB_OUTPUT for the build's arguments, as NAME=value lines; "
        "the files it reads and the code it runs are what COMPUTED_BUILD_INPUTS holds the "
        "trigger to",
    ),
]
