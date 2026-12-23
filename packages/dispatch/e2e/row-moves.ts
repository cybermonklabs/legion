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
};
