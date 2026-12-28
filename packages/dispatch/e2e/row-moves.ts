export type RowMove =
  | { readonly kind: "stub"; readonly to: string; readonly project: string }
  | { readonly kind: "dom"; readonly test: string }
  | { readonly kind: "go"; readonly test: string }
  | { readonly kind: "deleted"; readonly defectClass: string; readonly caughtBy: string };

export const rowMoves: Readonly<Record<string, RowMove>> = {
  "e2e/table-controls-interactions.e2e.ts › the Inbox makes every active filter reachable in the overflow or Filter panel › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "Inbox narrows values but moves the first row, overflows its bar, or omits a selected value",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Inbox shows all selected values under Filter without moving the first row at every width › chromium › ",
    },
  "e2e/table-controls.e2e.ts › the Agents page and the Delivery page draw every shared control their design gives them, and no other › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/table-controls-claims.test.tsx › Agents draws exactly its shared controls after a machine pick",
    },
  "e2e/table-controls-interactions.e2e.ts › a chip of the Inbox's bar that has the keyboard focus is shown whole, with its whole name, at every width, and where no whole chip fits +N more stands alone and lists every chip @webkit › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "a keyboard reader cannot reach all selected Inbox filter values and return to the trigger",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Tab reaches the Inbox filter fields and their selected values at every width @webkit › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › a chip of the Inbox's bar that has the keyboard focus is shown whole, with its whole name, at every width, and where no whole chip fits +N more stands alone and lists every chip @webkit › webkit › ":
    {
      kind: "deleted",
      defectClass:
        "a keyboard reader cannot reach all selected Inbox filter values and return to the trigger",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Tab reaches the Inbox filter fields and their selected values at every width @webkit › webkit › ",
    },
  "e2e/table-controls-interactions.e2e.ts › Clear filters stays in view in the Inbox's bar however many narrowings are on, wherever the bar is 640 px wide or wider, and is not drawn below › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "Clear filters is out of sight or fails to clear selected values while keeping search and section",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Inbox Clear filters is in reach and clears all selected values, but keeps search and section, at every width › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › the Inbox's chips that the line has no room for are listed behind one +N more, each drawn once, and a pointer takes one off from its panel, at every width its line draws chips @webkit › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "an active Inbox value is duplicated, missing, or cannot be removed by a real pointer without disturbing other filters",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Inbox lists each selected filter value once and a pointer removes Project PIER without touching other filters @webkit › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › the Inbox's chips that the line has no room for are listed behind one +N more, each drawn once, and a pointer takes one off from its panel, at every width its line draws chips @webkit › webkit › ":
    {
      kind: "deleted",
      defectClass:
        "an active Inbox value is duplicated, missing, or cannot be removed by a real pointer without disturbing other filters",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Inbox lists each selected filter value once and a pointer removes Project PIER without touching other filters @webkit › webkit › ",
    },
  "e2e/table-controls-interactions.e2e.ts › a chip taken off from the keyboard hands the focus to the next chip, then the previous, then the filter trigger, and Clear filters hands it to the trigger › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "removing a narrowing by keyboard strands or loses focus or changes the wrong narrowing",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Removing filters by keyboard keeps focus: in the Inbox field and in the List chips › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › each chip the Tab key reaches in the Inbox's Filter panel stands wholly inside the panel's visible box while the panel scrolls, at 390 @firefox › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "native Tab puts a focused Inbox filter control partly outside its actual scrollport",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Tab scrolls the narrow Inbox Filter popover to keep each field wholly in sight @firefox › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › each chip the Tab key reaches in the Inbox's Filter panel stands wholly inside the panel's visible box while the panel scrolls, at 390 @firefox › firefox › ":
    {
      kind: "deleted",
      defectClass:
        "native Tab puts a focused Inbox filter control partly outside its actual scrollport",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Tab scrolls the narrow Inbox Filter popover to keep each field wholly in sight @firefox › firefox › ",
    },
  "e2e/table-controls-interactions.e2e.ts › taking off the Inbox's only narrowing by its chip in the Filter panel at 390 leaves the focus on a control in sight, with the window scrolled a little or not at all, and no Clear filters is drawn there @webkit › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "removing the only Type narrowing leaves the reader focused out of sight or fails to restore the excluded threads",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › At 390 clearing the Inbox Type filter brings its threads back without hiding the focused control @webkit › chromium › ",
    },
  "e2e/table-controls-interactions.e2e.ts › taking off the Inbox's only narrowing by its chip in the Filter panel at 390 leaves the focus on a control in sight, with the window scrolled a little or not at all, and no Clear filters is drawn there @webkit › webkit › ":
    {
      kind: "deleted",
      defectClass:
        "removing the only Type narrowing leaves the reader focused out of sight or fails to restore the excluded threads",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › At 390 clearing the Inbox Type filter brings its threads back without hiding the focused control @webkit › webkit › ",
    },
  "e2e/issue-page-m.e2e.ts › an issue with no run draws no run entry › chromium › ": {
    kind: "dom",
    test: "web/src/__tests__/issue-page-m-claims.test.tsx › History draws no run or failure for an answered empty steps list",
  },
  "e2e/issue-page-m.e2e.ts › the history says when the runs fail to read, with a Retry › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/issue-page-m-claims.test.tsx › History isolates a refused steps read and catches up after 2 and 5 seconds",
    },
  "e2e/table-controls-interactions.e2e.ts › every narrowing that is no column opens from its page's one filter trigger › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/table-controls-interactions-claims.test.tsx › every narrowing that is no column opens from its page's one filter trigger",
    },
  "e2e/table-controls-interactions.e2e.ts › selecting a row moves no row, and the bar that appears is fixed over the list › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/table-controls-interactions.stub.e2e.ts › selecting a row moves no row, and the bar that appears is fixed over the list › stub › ",
    },
  "e2e/table-controls-interactions.e2e.ts › the selection bar stands centred on the column of the list it marks, clear of the Navigation, its rail and its drawer, on the project List, the Inbox and the Inbox drawer › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/table-controls-interactions.stub.e2e.ts › the selection bar stands centred on the column of the list it marks, clear of the Navigation, its rail and its drawer, on the project List, the Inbox and the Inbox drawer › stub › ",
    },
  "e2e/table-controls-interactions.e2e.ts › the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/table-controls-interactions.stub.e2e.ts › the Inbox selection bar sits 16 px above the viewport bottom on the page and in the drawer › stub › ",
    },
  "e2e/table-controls-interactions.e2e.ts › a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768 › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/table-controls-interactions.stub.e2e.ts › a picked value too long for its list's trigger ends in an ellipsis before a whole chevron, at 1024x768 › stub › ",
    },
  "e2e/deep-layout.e2e.ts › a version stored without its deepest level fails step 0 before any geometry is read › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 0 of the deep documents compares each drawing with its fixture's shape, and no test checks that comparison",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › a version stored with its h1 as an h2 fails step 0 before any geometry is read › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 0 of the deep documents compares each drawing with its fixture's shape, and no test checks that comparison",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › a version stored with two sibling items merged into one fails step 0 before any geometry is read › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 0 of the deep documents compares each drawing with its fixture's shape, and no test checks that comparison",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › step 0 rejects hidden headings and keeps visible boxless, zero-width and empty blocks › chromium-layout › ":
    {
      caughtBy:
        "e2e/deep-layout.e2e.ts › every empty item of nested-empty-items is drawn, for a step 0 that drops empty blocks; nothing for one that counts hidden headings as drawn",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › step 0 rejects a real outliner fold without changing the document › chromium-layout › ":
    {
      caughtBy:
        "nothing: no test checks that step 0 reports a fold; e2e/outliner.e2e.ts › heading and list folds are reader-local and preserve remote edits checks the fold itself",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › step 5 rejects blur, a range and a moved DOM selection › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 5 of the deep documents reads the caret, and no test checks that reading",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/deep-layout.e2e.ts › step 2 reports a column moved 2 px, a margin or panel 2 px shorter, and a panel that scrolls › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 2 of the deep documents compares the page around the document, and no test checks that comparison",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/shallow-layout.e2e.ts › the 2 px control parts a kept corpus document that draws a list or a quote from the base at each window › chromium-layout › ":
    {
      caughtBy:
        "each shallow corpus case, which parts the head from its base by 2 px where it draws a list or a quote",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/shallow-layout.e2e.ts › step 3 passes over text the page does not draw and reports text it draws 0 px wide › chromium-layout › ":
    {
      caughtBy:
        "nothing: step 3 measures each text's room, and no test checks which texts it leaves out",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/shallow-layout.e2e.ts › step 3 reports a task's inline paragraph whose line a box beside it leaves short of twenty zeros in an item wide enough for them › chromium-layout › ":
    {
      caughtBy:
        "nothing: no test checks that step 3 reports a short line; e2e/task-items.e2e.ts › a document's task items keep each checkbox on its text's line checks where the box stands",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/shallow-layout.e2e.ts › a page loaded at 1280x720 and resized to 390x844 is no load at 390x844 › chromium-layout › ":
    {
      caughtBy: "nothing: each shallow case checks its page's load, and no test checks that check",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
  "e2e/shallow-layout.e2e.ts › a fitting real base with a different source tree still exposes a 2 px head geometry change › chromium-layout › ":
    {
      caughtBy:
        "nothing: the shallow cases open a second build only when DISPATCH_E2E_LAYOUT_BASE_WEB_DIST names one",
      defectClass: "a fault of the layout check itself, which Dispatch does not hold",
      kind: "deleted",
    },
};
