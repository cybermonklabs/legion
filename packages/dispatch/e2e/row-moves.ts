export type RowMove =
  | { readonly kind: "stub"; readonly to: string; readonly project: string }
  | { readonly kind: "dom"; readonly test: string }
  | { readonly kind: "go"; readonly test: string }
  | { readonly kind: "deleted"; readonly defectClass: string; readonly caughtBy: string };

export const rowMoves: Readonly<Record<string, RowMove>> = {
  "e2e/table-controls.e2e.ts › the Agents page and the Delivery page draw every shared control their design gives them, and no other › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/table-controls-claims.test.tsx › Agents draws exactly its shared controls after a machine pick",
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
