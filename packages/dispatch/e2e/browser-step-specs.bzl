"""The spec files no browser spec group runs, which the step targets of the BUILD file run."""

# The wall-clock specs the three -alone projects run one at a time: configurations.ts's
# clockSpecNames, each as its file. e2e/__tests__/full-lane.test.ts holds this list to that one.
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
    "e2e/textarea-list-newline-timing.e2e.ts",
]

# The other files the full lane's parallel projects leave out (e2e/playwright.config.ts's
# testIgnore of chromium, iphone, webkit and firefox): the bus file, the ask card's pictures (run
# only where their project is named), the verified GitHub snippet file (the OIDC two-process
# profile), the view-switch timings (on demand), the other stub engines' spec, the visual file and
# the nesting-layout specs (E2E_LAYOUT_SPECS, below). The .multiprocess.e2e.ts files are left out
# by their suffix.
# e2e/__tests__/full-lane.test.ts holds the groups' union, every spec file but these, to the files
# the full lane's projects select.
E2E_OTHER_STEP_SPECS = [
    "e2e/answer-parties.bus.e2e.ts",
    "e2e/ask-card-pictures.e2e.ts",
    "e2e/deep-layout.e2e.ts",
    "e2e/github-line-snippets.e2e.ts",
    "e2e/issue-page-view-ack.e2e.ts",
    "e2e/margin-ask-layout.e2e.ts",
    "e2e/shallow-layout.e2e.ts",
    "e2e/stub-engines.stub.e2e.ts",
    "e2e/visual.e2e.ts",
]

# The complete nesting-layout specs, which the `chromium-layout` project alone selects
# (configurations.ts's nestingLayoutSpecs) and the layout target runs, apart from the spec groups.
# e2e/__tests__/full-lane.test.ts holds this list to that pattern and to E2E_OTHER_STEP_SPECS.
E2E_LAYOUT_SPECS = [
    "e2e/deep-layout.e2e.ts",
    "e2e/margin-ask-layout.e2e.ts",
    "e2e/shallow-layout.e2e.ts",
]
