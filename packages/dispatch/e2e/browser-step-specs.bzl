"""The spec files no browser spec group runs.

The step targets of the BUILD file run them, except the specs that e2e_population names on demand
with the reason no target runs them.
"""

E2E_CLOCK_SPECS = [
    "e2e/zz-timing-load.e2e.ts",
    "e2e/zz-timing-press.e2e.ts",
    "e2e/agent-workspace-budget.e2e.ts",
    "e2e/agent-workspace-timing.e2e.ts",
    "e2e/code-highlighting-timing.e2e.ts",
    "e2e/conversation-large.e2e.ts",
    "e2e/deep-documents.e2e.ts",
    "e2e/heavy-bodies.e2e.ts",
    "e2e/markdown-table-speed.e2e.ts",
    "e2e/model-aid-latency.e2e.ts",
    "e2e/nested-directive.e2e.ts",
    "e2e/textarea-list-newline-timing.e2e.ts",
    "e2e/threads-large.e2e.ts",
]

E2E_OTHER_STEP_SPECS = [
    "e2e/answer-parties.bus.e2e.ts",
    "e2e/deep-layout.e2e.ts",
    "e2e/doc-links.e2e.ts",
    "e2e/github-line-snippets.e2e.ts",
    "e2e/search-tiers.e2e.ts",
    "e2e/shallow-layout.e2e.ts",
    "e2e/visual.e2e.ts",
]

E2E_LAYOUT_SPECS = [
    "e2e/deep-layout.e2e.ts",
    "e2e/shallow-layout.e2e.ts",
]
