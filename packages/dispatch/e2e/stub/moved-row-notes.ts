export const unchangedByTheMove =
  "unchanged - the move renames the file and lifts the shared seeding into the fixture, and touches no line of what the row asserts";

const newInInfra3135 =
  "new in INFRA-3135 (cybermonklabs/legion#3729): written for the stubbed layer with no copy before it, so no move touched it";

const NEW_IN_THE_STUBBED_LAYER =
  "new - written in the stubbed layer from the start (dispatch://INFRA-5200), with no real-stack copy that moved";

export const newInTheStubbedLayer: Readonly<Record<string, string>> = {
  "inbox-approval-layout.stub.e2e.ts": NEW_IN_THE_STUBBED_LAYER,
  "issue-header-layout.stub.e2e.ts": NEW_IN_THE_STUBBED_LAYER,
  "layout-measure.stub.e2e.ts": NEW_IN_THE_STUBBED_LAYER,
  "layout-measure-column.stub.e2e.ts": NEW_IN_THE_STUBBED_LAYER,
  "layout-rule.stub.e2e.ts": NEW_IN_THE_STUBBED_LAYER,
  "stub-engines.stub.e2e.ts":
    "new in INFRA-8839: the stubbed layer's own rows in WebKit and Firefox, written there with no real-stack copy that moved",
};

const newInInfra6781 =
  "new in INFRA-6781: written for R8 in the stubbed layer, with no earlier row that moved";

export const movedRowNotes: Record<string, string> = {
  "agent-name.stub.e2e.ts › a claimed List row and Board card open their issue by keyboard, and the claim's agent link opens the agent":
    'the List\'s row is read inside the issues table this branch ships (`getByRole("table", { name: "Project issues table" })`), since `[data-issue-row]` alone now also matches the Board\'s own rows; every key, link and address it asserts is main\'s',
  "keyboard-issue.stub.e2e.ts › j and k cross a collapsed band instead of dead-ending in it, and reach its rows once it opens":
    "the bands are the table's status groups: the row opens `?group=status&sort=key&nofilter=1`, collapses Todo through its heading button rather than a `details` summary, and walks the same four rows in the same order with the same keys. What it asserts - that j steps over a collapsed group and k comes back, and that opening it puts its rows between the two they sit between - is main's",
  "keyboard-issue.stub.e2e.ts › the project List view roves with j/k and opens the focused row with Enter and o":
    "the three rows are read inside the issues table rather than through the old `Todo issues` list; the roving, Enter, o and the shortcuts dialog are main's",
  "keyboard-issue.stub.e2e.ts › with every band collapsed j and k do nothing and ? greys them, and opening one restores both":
    "the bands are the table's status groups, collapsed through their heading buttons; what the row asserts - no rows, the keys doing nothing, the two shortcuts greyed, and both restored when one group opens - is main's",
  "keyboard-palette.stub.e2e.ts › a List row's own row runs on the row that opened the palette, and its movement keys are no rows":
    "the row is read inside the issues table; everything the palette does in it is main's",
  "nav.stub.e2e.ts › issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes":
    "the row also checks the page's engine against the project configuration; the navigation checks are unchanged",
  "polish.stub.e2e.ts › project filters stay collapsed until needed and margin asks use the compact composer":
    "the project list half is the table: there is no collapsed filter strip to open, so the row asserts the table is drawn with no popover open, picks a label in the column filter and reads the trigger's own name. The board, inbox, margin and agents halves, and every screenshot, are main's",
  "project.stub.e2e.ts › a 1,000-character table search stays inside the page @phone":
    'renamed from "a 1,000-character search filter\'s chip ends in an ellipsis inside its row": the table has no filter chip, so the claim the same 1,000 characters make is that the search box and the page stay inside the viewport at both widths',
  "project.stub.e2e.ts › clearing the table search keeps the next keystroke in the search box":
    "renamed from \"clearing the issue search keeps the strip open and the next keystroke in the search box\": the table's toolbar holds the search box with no strip to keep open, and what is left - the address, the cleared value, focus and the next keystroke - is main's",
  "project.stub.e2e.ts › status groups stay expandable":
    "the table's status groups are collapsed and expanded by their heading buttons; the test opens the Status filter to include Done and groups the rows by status",
  "keyboard-palette.stub.e2e.ts › g d opens the route's project Documents, from an issue key or a project path, and g p picks a project":
    "changed in one assertion, and this is the one row of the move that changed at all: the count of rows the query leaves is the Projects group's rather than main's dialog-wide one. Measured in this issue's pod, the row runs in two modes and they differ: on replay the bar's search is aborted, because no recording answers `/api/v1/search`, and `Operations` is the only row; in a recording run against the real harness the bar also offers `Make a new issue from \"operations\"`. The Projects group holds one row in both. Everything else is main's, Enter included: `g d` reads the route's project before and after, the group is visible, and Enter on the highlighted row opens `/projects/OPS/issues`",
  "table-controls.stub.e2e.ts › the Inbox is rows with their marks and no table, and opening one opens the reading pane at its own width":
    newInInfra3135,
  "table-controls.stub.e2e.ts › k-no-growth: no narrowing, panel, display menu or selection moves the first row of a page on the bar's slots, in the layout its bar's width gives @phone":
    newInInfra6781,
};
