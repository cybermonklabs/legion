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
  "e2e/issue-page-i.e2e.ts › Tab enters and leaves the tree at one stop and every move keeps the row on screen › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/issue-page-i-keyboard.stub.e2e.ts › Tab enters and leaves the tree at one stop and each key keeps the row on screen › stub › ",
    },
  "e2e/issue-page-i.e2e.ts › the tree's keys move, fold, zoom and open the focused node › chromium › ":
    {
      kind: "stub",
      project: "stub",
      to: "e2e/issue-page-i-keyboard.stub.e2e.ts › the tree's keys move, fold, zoom and cycle the outline › stub › ",
    },
};
