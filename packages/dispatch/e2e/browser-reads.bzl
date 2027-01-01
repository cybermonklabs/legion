"""What a browser harness module opens by path beside its imports."""

E2E_READS = {
    "e2e/agent-codex-kinds.e2e.ts": ["//packages/claude-envoy:reads_dispatch"],
    "e2e/agent-reasoning-open.e2e.ts": [
        "//packages/claude-envoy:reads_dispatch",
        "//packages/claude-envoy:reads_dispatch_reasoning_open",
    ],
    "e2e/ask-header-rows.ts": ["web/src/styles.css"],
    "e2e/broker-approval.e2e.ts": [
        "e2e/broker-signin-client-secret",
        "e2e/run-broker.sh",
        "//packages/envoy/scripts:lib/pg-url.sh",
    ],
    "e2e/chromium-network.ts": ["e2e/chromium-netlink.c"],
    "e2e/csp.e2e.ts": ["e2e/fixtures/file-kinds/clip.webm"],
    "e2e/disk-stall.ts": ["e2e/fsync-stall.c"],
    "e2e/document-issue-queries.e2e.ts": [
        "//packages/envoy/internal/dispatch/pmdoc:reads_dispatch",
    ],
    "e2e/dispatch-cli.ts": ["//packages/dispatch-client:dispatch_cli"],
    "e2e/fake-github-oauth.ts": ["e2e/testdata/github-provider/**"],
    "e2e/file-kinds.ts": ["e2e/fixtures/file-kinds/**"],
    "e2e/github-events.ts": ["e2e/testdata/github-provider/events/**"],
    "e2e/hand-written-rows.ts": ["//packages/envoy/internal/dispatch/store/storetest/facts:hand_written_rows.sql"],
    "e2e/harness-reaper.ts": ["e2e/reaper.ts"],
    "e2e/issue-page-dashboard.e2e.ts": [
        "web/src/features/issue-page/FocusedNodeFacts.tsx",
        "web/src/features/issue-page/IssueComposer.tsx",
    ],
    "e2e/layout-check.ts": ["e2e/fonts/**"],
    "e2e/schema-admission.ts": ["//packages/contracts:schemas/block-schema.schema.json"],
    "e2e/sender-badge.e2e.ts": ["e2e/fonts/noto-emoji/**"],
    "e2e/served-addresses.e2e.ts": ["e2e/run-signin-issuer.sh"],
    "e2e/task-drawing/paint-probes.ts": [
        "web/src/features/refs/MarkdownBody.tsx",
        "web/src/features/refs/markdown-engine.ts",
        "web/src/features/refs/paint-inline-markdown.ts",
    ],
    "e2e/task-drawing/transitions-hiding-off.ts": ["e2e/task-drawing/transitions-hiding-off.json"],
    "e2e/verified-identity.ts": ["e2e/testdata/identity/dev-oidc-id-token.reused-email-new-subject.runtime-verified.json"],
    "e2e/visual.e2e.ts": ["e2e/visual-time.css"],
}
