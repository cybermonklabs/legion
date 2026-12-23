"""What a browser harness module opens by path beside its imports."""

# Each entry names a module of the browser import graph (e2e/browser-imports.ts) and what it reads
# at run time that is no module of that graph: a file of this package, a `glob` pattern (a path
# holding `*`) or a `//` label. A browser spec group's inputs (e2e/import-closure.bzl) hold the
# entries of every module its import closure holds. e2e/__tests__/browser-reads.test.ts holds this
# table to every file of this package that an e2e/ module names by
# `new URL("<path>", import.meta.url)`; a read through a computed path (layout-check.ts's fonts,
# served-addresses.e2e.ts's scripts, paint-probes.ts's sources) is listed here by hand.
E2E_READS = {
    "e2e/agent-codex-kinds.e2e.ts": ["//packages/claude-envoy:reads_dispatch"],
    "e2e/agent-reasoning-open.e2e.ts": [
        "//packages/claude-envoy:reads_dispatch",
        "//packages/claude-envoy:reads_dispatch_claude_thinking",
    ],
    "e2e/ask-header-rows.ts": ["web/src/styles.css"],
    "e2e/broker-approval.e2e.ts": [
        "e2e/broker-signin-client-secret",
        "e2e/run-broker.sh",
        "//packages/envoy/scripts:lib/pg-url.sh",
    ],
    "e2e/chromium-network.ts": ["e2e/chromium-netlink.c"],
    "e2e/disk-stall.ts": ["e2e/fsync-stall.c"],
    "e2e/dispatch-cli.ts": ["//packages/envoy-client:dispatch_cli"],
    "e2e/fake-github-oauth.ts": ["e2e/testdata/github-provider/**"],
    "e2e/file-kinds.ts": ["e2e/fixtures/file-kinds/**"],
    "e2e/github-events.ts": ["e2e/testdata/github-provider/events/**"],
    "e2e/issue-page-dashboard.e2e.ts": [
        "web/src/features/issue-page/FocusedNodeFacts.tsx",
        "web/src/features/issue-page/IssueComposer.tsx",
    ],
    "e2e/layout-check.ts": ["e2e/fonts/**"],
    "e2e/markdown-table-width.e2e.ts": ["e2e/fixtures/long-text-table.md"],
    "e2e/served-addresses.e2e.ts": ["e2e/run-signin-issuer.sh"],
    "e2e/shard-reporter.ts": ["e2e/shard-weights.json"],
    "e2e/table-controls-coverage.ts": ["e2e/__tests__/fixtures/table-controls-base-inventory.tsv"],
    # paint-probes.ts reads the text of each source its TARGETS name, to find a function's
    # declaration line.
    "e2e/task-drawing/paint-probes.ts": [
        "web/src/features/refs/MarkdownBody.tsx",
        "web/src/features/refs/markdown-engine.ts",
        "web/src/features/refs/paint-inline-markdown.ts",
    ],
    "e2e/task-drawing/transitions-hiding-off.ts": ["e2e/task-drawing/transitions-hiding-off.json"],
    "e2e/verified-identity.ts": ["e2e/testdata/identity/dev-oidc-id-token.reused-email-new-subject.runtime-verified.json"],
    "e2e/visual.e2e.ts": ["e2e/visual-time.css"],
}
