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
