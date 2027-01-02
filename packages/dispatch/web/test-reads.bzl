"""Files opened by Dispatch web tests outside the import graph, relative to packages/dispatch."""

_PMDOC = "../envoy/internal/dispatch/pmdoc/testdata/"
_API = "../envoy/internal/dispatch/api/testdata/"
_STYLES = ["web/src/styles.css"]

WEB_WIDE_READS = {
    "web/src/__tests__/v2-write-keys.test.ts": ["web/src/", "../contracts/schemas/dispatch-openapi-v2/paths/"],
    "web/src/features/search/plan-card/run-view-split.test.ts": ["web/src/"],
    "web/src/features/shell/keymap.test.ts": ["web/src/", "../proof-editor/src/"],
    "web/src/theme/no-raw-colors.test.ts": ["web/src/"],
    "web/src/theme/text-on-background.test.ts": ["web/src/"],
    "web/src/theme/theme-tokens.test.ts": ["web/src/"],
}

WEB_READS = WEB_WIDE_READS | {
    "../design/checks/classes-in-build-css.ts": [],
    "../design/checks/design-rules.ts": ["../design/checks/rules/"],
    "../design/checks/raw-color-pattern.ts": [],
    "../proof-editor/src/lib.css": ["../proof-editor/src/nesting-room.css", "../proof-editor/src/outliner.css"],
    "../test-fixtures/src/deadline.ts": [],
    "../test-fixtures/src/host-tools.ts": [],
    "../test-fixtures/src/remove-trees.ts": [],
    "../test-fixtures/src/row-clock.ts": [],
    "../test-fixtures/src/temporary-directories.ts": [],
    "../test-fixtures/src/timer-record.ts": [],
    "web/scripts/contributions/render.ts": ["web/scripts/contributions/kinds/"],
    "web/src/__tests__/pmdoc-fixtures.ts": [
        _PMDOC + "fixtures.json",
        _PMDOC + "task-form-live.json",
        _PMDOC + "task-form-near.json",
        _PMDOC + "task-form-paste.json",
    ],
    "web/src/api/results-reads.property.test.ts": ["web/src/api/results-reads-masks.txt"],
    "web/src/features/agent-view/AgentConversationPage.test.tsx": ["../claude-envoy/tests/fixtures/codex/conversation-kinds.frames.json"],
    "web/src/features/credentials/logic/signins.test.ts": ["../contracts/fixtures/short-thumbprint.json"],
    "web/src/features/dashboard/tiles.test.ts": ["web/src/features/dashboard/fixtures/"],
    "web/src/features/doc/decision-blocks.test.ts": ["../contracts/fixtures/decision-blocks/"],
    "web/src/features/going/card/useGoingAnswer.test.ts": ["../envoy/going/testdata/answer-text.json"],
    "web/src/features/inbox/AskCard.test.tsx": ["../contracts/fixtures/decision-blocks/"],
    "web/src/features/inbox/inbox-counts.test.ts": [_API + "inbox-counts.json"],
    "web/src/features/issue-page/plan-filter/gantt-chart.test.ts": [
        "web/src/features/issue-page/plan-filter/plan-chart-fixture.json",
        "web/src/features/issue-page/plan-filter/steps-fixtures/",
    ],
    "web/src/features/issue-page/words-scroll-fixtures.ts": _STYLES,
    "web/src/features/issue/parent-status/status-change-fixtures.ts": [_API + "status-change/"],
    "web/src/features/issue/useIssueDrafts.exploration.test.ts": [],
    "web/src/features/push/browser-push.ts": ["web/public/push-label.js"],
    "web/src/features/refs/code-highlighting-engines.test.ts": ["web/src/features/refs/__fixtures__/code/"],
    "web/src/features/refs/dashboard-pages-file.test.ts": ["../contracts/src/dashboard-pages.json"],
    "web/src/features/refs/head-refs.test.ts": ["../envoy/internal/dispatch/text/testdata/head-refs.json"],
    "web/src/features/refs/referenced-by-source-keys.test.ts": [
        "../envoy/internal/dispatch/refs/testdata/referenced-by-source-shapes.json",
    ],
    "web/src/features/search/plan-card/step-words.test.ts": ["../envoy/going/question/question.go"],
    "web/src/first-route.test.ts": [
        "web/src/features/refs/markdown-engine-code.ts",
        "web/src/first-route.ts",
        "web/src/main.tsx",
        "web/src/route-data.ts",
        "web/src/route-loaders.ts",
    ],
    "web/src/precompressed-assets.test.ts": [],
    "web/src/precompressed-assets.ts": [],
    "web/src/theme/built-css-tokens.test.ts": ["web/src/theme/fixtures/"],
    "web/src/theme/page-palette-fixture.ts": _STYLES,
    "web/src/theme/page-palette.test.ts": [
        "../design/src/theme.css",
        "../design/src/ui/",
    ],
    "web/src/theme/read-app-styles.ts": ["../design/src/theme.css", "web/src/styles.css"],
    "web/src/theme/theme-colours.test.ts": _STYLES + ["../design/src/theme.css"],
    "web/src/theme/typography.test.ts": [],
}

# Broad tests supply the scan roots themselves. The design checks' shared path-taking utilities
# get paths from their callers (the only Dispatch caller that walks the tree is the raw-colour
# test). The test-fixture modules below read only the host or temporary paths made for the test,
# the palette test lists the design package's controls, the typography test reads only the
# installed tailwindcss package's stylesheets, and the app-styles reader and the theme-colours test
# find the design theme through the design package's exports.
WEB_DYNAMIC_READERS = sorted(WEB_WIDE_READS.keys()) + [
    "../design/checks/classes-in-build-css.ts",
    "../design/checks/design-rules.ts",
    "../design/checks/raw-color-pattern.ts",
    "../test-fixtures/src/host-tools.ts",
    "../test-fixtures/src/remove-trees.ts",
    "../test-fixtures/src/temporary-directories.ts",
    "web/scripts/contributions/render.ts",
    "web/src/features/push/browser-push.ts",
    "web/src/precompressed-assets.test.ts",
    "web/src/precompressed-assets.ts",
    "web/src/theme/page-palette.test.ts",
    "web/src/theme/read-app-styles.ts",
    "web/src/theme/theme-colours.test.ts",
    "web/src/theme/typography.test.ts",
]
