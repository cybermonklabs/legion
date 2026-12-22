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
  "e2e/refetch-budget.e2e.ts › budget: 20 title writes to issues the page does not show send at most 5 reads, and a change the page shows lands within 2 s › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › budget: 20 title writes to issues the page does not show send at most 5 reads, and a change the page shows lands within 2 s",
    },
  "e2e/refetch-budget.e2e.ts › first load: a page citing 50 issues sends as many reads as it did before the status mark, one summary of each issue › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › first load: a page citing 50 issues sends as many reads as it did before the status mark, one summary of each issue",
    },
  "e2e/refetch-budget.e2e.ts › status writes: moving and closing a cited issue each send no more reads than renaming it, and a newly cited issue's summary is read once › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › status writes: moving and closing a cited issue each send no more reads than renaming it, and a newly cited issue's summary is read once",
    },
  "e2e/refetch-budget.e2e.ts › status writes' control: a read of /api/v1/credential-requests that a move sets off counts against the move, and the row fails › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › status writes' control: a read of /api/v1/credential-requests that a move sets off counts against the move, and the row fails",
    },
  "e2e/refetch-budget.e2e.ts › status writes' control: a read of /api/v1/agents/states that a move sets off counts against the move, and the row fails › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › status writes' control: a read of /api/v1/agents/states that a move sets off counts against the move, and the row fails",
    },
  "e2e/refetch-budget.e2e.ts › sidebar: an issue event while the sidebar's first reads are in flight discards none of them › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › sidebar: an issue event while the sidebar's first reads are in flight discards none of them",
    },
  "e2e/refetch-budget.e2e.ts › pin: a pin from another tab shows in this tab's sidebar within 2 s with one pinned-list read › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › pin: a pin from another tab shows in this tab's sidebar within 2 s with one pinned-list read",
    },
  "e2e/refetch-budget.e2e.ts › project board: 20 title writes 250 ms apart send at most 7 list reads and the last title shows within 2 s › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/refetch-budget.test.tsx › project board: 20 title writes 250 ms apart send at most 7 list reads and the last title shows within 2 s",
    },
};
