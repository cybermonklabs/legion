"""The spec files no browser spec group runs, which the step targets of the BUILD file run."""

# The wall-clock specs the three -alone projects run one at a time: configurations.ts's
# clockSpecNames, each as its file. e2e/__tests__/pull-request-lane.test.ts holds this list to that
# one.
E2E_CLOCK_SPECS = [
    "e2e/agent-workspace-budget.e2e.ts",
    "e2e/agent-workspace-timing.e2e.ts",
    "e2e/block-places.e2e.ts",
    "e2e/conversation-large.e2e.ts",
    "e2e/deep-documents.e2e.ts",
    "e2e/heavy-bodies.e2e.ts",
    "e2e/inbox-dismissed-timing.e2e.ts",
    "e2e/nested-directive.e2e.ts",
    "e2e/priority-page-lab.e2e.ts",
    "e2e/selection-in-view-cost.e2e.ts",
]

# The page-load file the two load targets run, each in its own project (configurations.ts's
# loadSpecNames): e2e_chromium_load and e2e_iphone_load. No parallel or clock project selects it.
E2E_LOAD_SPECS = [
    "e2e/issue-page-load.e2e.ts",
]

# The other files the lanes' parallel projects leave out (e2e/playwright.config.ts's testIgnore of
# chromium, iphone, webkit and firefox): the bus file, the ask card's pictures (run only where
# their project is named), the verified GitHub snippet file (the OIDC two-process profile), the
# view-switch timings (on demand) and the visual file. The .multiprocess.e2e.ts files are left out
# by their suffix. e2e/__tests__/pull-request-lane.test.ts holds the groups' union, every spec file
# but these, to the files each lane's projects select.
E2E_OTHER_STEP_SPECS = [
    "e2e/answer-parties.bus.e2e.ts",
    "e2e/ask-card-pictures.e2e.ts",
    "e2e/github-line-snippets.e2e.ts",
    "e2e/issue-page-view-ack.e2e.ts",
    "e2e/visual.e2e.ts",
]
