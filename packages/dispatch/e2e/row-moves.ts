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
  "e2e/table-controls-interactions.e2e.ts › every narrowing that is no column opens from its page's one filter trigger › chromium › ":
    {
      kind: "dom",
      test: "web/src/__tests__/table-controls-interactions-claims.test.tsx › every narrowing that is no column opens from its page's one filter trigger",
    },
};
