/** Where each browser row that left its spec went, keyed by the row's identity before it left:
 *  `<spec file> › <title path> › <project> › <parameterized case>`, the case empty for a row that
 *  has none (`e2e/tools/row-identity.ts` builds and parses it). One entry per (row, project,
 *  case), so a row that ran in three engines has three entries, and each engine it keeps is
 *  paired with the project that now runs it.
 *
 *  `bun e2e/tools/row-diff.ts --base <report> --head <report>` reads this file: a row of the base
 *  report that the head does not run passes only with an entry here, and an entry whose row the
 *  head still runs on the real stack fails it. */
export type RowMove =
  /** Moved to the stubbed layer. `to` is the new row's whole identity, `project` its project
   *  again, so a reader of an engine row's pair sees the engine it kept without parsing. */
  | { readonly kind: "stub"; readonly to: string; readonly project: string }
  /** Moved to a DOM test: `<test file> › <test name of its JUnit case>`. */
  | { readonly kind: "dom"; readonly test: string }
  /** Moved to a Go test: the test name with its subtest, as `go test -run` names it. */
  | { readonly kind: "go"; readonly test: string }
  /** Gone, with the class of defect it caught and the identity of the row that still catches it. */
  | { readonly kind: "deleted"; readonly defectClass: string; readonly caughtBy: string };

export const rowMoves: Readonly<Record<string, RowMove>> = {
  "e2e/table-controls.e2e.ts › the Agents page and the Delivery page draw every shared control their design gives them, and no other › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/table-controls-claims.test.tsx › Agents draws exactly its shared controls after a machine pick",
    },
  "e2e/table-controls-interactions.e2e.ts › however many narrowings are on, the Inbox's bar stays one line at every width, its chips behind +N more or, below 640 px, in its Filter panel › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "Inbox narrows values but moves the first row, overflows its bar, or omits a selected value",
      caughtBy:
        "e2e/table-controls-interactions.e2e.ts › Inbox shows all selected values under Filter without moving the first row at every width › chromium › ",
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
  "e2e/table-controls.stub.e2e.ts › one search box and chip across the Inbox and the Board, one bar trigger across the Board and the List, and the List's compact row behaving alike › stub › ":
    {
      kind: "deleted",
      defectClass:
        "The Inbox filter is missing the selected project or pointer removal leaves it selected; the Board and List still remove their chips",
      caughtBy:
        "e2e/table-controls.stub.e2e.ts › Inbox and Board share search and Filter style; Inbox, Board and List can remove a narrowing › stub › ",
    },
  "e2e/table-controls.stub.e2e.ts › k-bar: each page on the bar's slots draws its design's controls and no other, quiet at rest, with its trigger's count, its chips and its panel's list @phone › stub › ":
    {
      kind: "deleted",
      defectClass:
        "A page bar draws the wrong controls or omits a selected field option and its actual removal",
      caughtBy:
        "e2e/table-controls.stub.e2e.ts › k-bar: each page draws its controls quiet at rest, and Filter counts and lists the chosen values @phone › stub › ",
    },
  "e2e/table-controls.stub.e2e.ts › k-bar: each page on the bar's slots draws its design's controls and no other, quiet at rest, with its trigger's count, its chips and its panel's list @phone › stub-phone › ":
    {
      kind: "deleted",
      defectClass:
        "A page bar draws the wrong controls or omits a selected field option and its actual removal",
      caughtBy:
        "e2e/table-controls.stub.e2e.ts › k-bar: each page draws its controls quiet at rest, and Filter counts and lists the chosen values @phone › stub-phone › ",
    },
  "e2e/table-controls.e2e.ts › the Inbox's agent narrowing draws the shared chip, as the row's other narrowings do › chromium › ":
    {
      kind: "deleted",
      defectClass:
        "Filter omits or duplicates the agent or Type, or removal leaves the agent active",
      caughtBy:
        "e2e/table-controls.e2e.ts › the Inbox lists the named agent beside Type in Filter and exits the agent narrowing › chromium › ",
    },
};
