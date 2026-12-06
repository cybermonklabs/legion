COMPUTED_BUILD_INPUTS: list[tuple[str, str, str, str]] = [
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
        "reads, and no pattern of the worker_image filter matches that script, so the step "
        "justifies no breadth of the trigger",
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
]

# The worker_image filter, kept by hand: gates worker-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads.
EXCLUDED = excluded('worker_image', "gates worker-image.yaml's image build; .github/scripts/check-image-trigger-paths.sh proves it covers every file the build reads", [
    '.github/workflows/ci.yaml',
    '.github/workflows/ci-job-ci-filters.yaml',
    '.github/ci-gates/worker-image.py',
    '.github/workflows/worker-image.yaml',
    'package.json',
    'bun.lock',
    'patches/**',
    'packages/claude-envoy/**',
    'packages/proof-editor/package.json',
    'packages/proof-editor/proof-sdk-*.tgz',
    'packages/dispatch/package.json',
    'packages/dispatch/e2e/package.json',
    'packages/test-fixtures/package.json',
    'docs/site/package.json',
    'packages/daemon/**',
    'packages/pi-envoy/**',
    'packages/pi-legion/**',
    'packages/pi-shared/**',
    'packages/envoy-client/**',
    'packages/cipher-client/**',
    'packages/contracts/**',
    'skills/**',
    'go.work',
    'go.work.sum',
    'packages/envoy/*',
    'packages/envoy/agentloop/**',
    'packages/envoy/awsbody/**',
    'packages/envoy/cipheraddr/**',
    'packages/envoy/cipherclient/**',
    'packages/envoy/ciphertest/**',
    'packages/envoy/clitest/**',
    'packages/envoy/cmd/**',
    'packages/envoy/deploy/**',
    'packages/envoy/dispatchblocks/**',
    'packages/envoy/dispatchbody/**',
    'packages/envoy/docker/**',
    'packages/envoy/docs/**',
    'packages/envoy/going/**',
    'packages/envoy/githubrate/**',
    'packages/envoy/httpoutage/**',
    'packages/envoy/internal/**',
    'packages/envoy/legiontasks/**',
    'packages/envoy/listenerwire/**',
    'packages/envoy/listenfd/**',
    'packages/envoy/loadtest/**',
    'packages/envoy/migrationid/**',
    'packages/envoy/modelreplay/**',
    'packages/envoy/natscred/**',
    'packages/envoy/natsgrant/**',
    'packages/envoy/roleholder/**',
    'packages/envoy/scripts/**',
    'packages/envoy/sessiontiming/**',
    'packages/envoy/subjectforms/**',
    'packages/envoy/natsversion/**',
    'packages/envoy/steprecord/**',
    'packages/envoy/testnatsimages/**',
    'packages/envoy/testnatsinprocess/**',
    'packages/envoy/tlstimeout/**',
    'packages/envoy/testparallel/**',
    'packages/envoy/testnatscallout/**',
    'packages/envoy/testexec/**',
    'packages/envoy/lockwaittest/**',
    '.omp-pin',
    '.bun-version',
    '.dockerignore',
    'scripts/pi-plugin-prepack.sh',
    'scripts/third-party-notices.ts',
    'scripts/go-third-party-notices.sh',
    'scripts/assemble-third-party-notices.sh',
    'scripts/daemon-contract.sh',
    'scripts/daemon-contract-order.sh',
    '!**/node_modules/**',
    '!**/dist/**',
    '!**/build/**',
    '!**/coverage/**',
    '!**/docker-data/**',
    '!skills/AGENTS.md',
    '!packages/envoy/**/*_test.go',
    '!packages/envoy/internal/integration/**',
    '!packages/envoy/internal/smoke/**',
    '!packages/envoy/deploy/**',
    '!packages/envoy/infra/**',
    '!packages/*/.changes/**',
    'packages/envoy/testpool/**',
    'packages/envoy/natsurl/**',
    'packages/envoy/natsconn/**',
    'packages/envoy/fileerr/**',
    'packages/envoy/pgdsn/**',
    'packages/envoy/programfile/**',
])
