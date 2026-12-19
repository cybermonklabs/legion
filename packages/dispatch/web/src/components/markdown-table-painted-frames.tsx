import { type ReactNode, useLayoutEffect } from "react";

import { type PaintedTables, registerFramedTables } from "./markdown-table-paint";

/**
 * The frames of a complete paint's tables (`useRenderedMarkdown`), part of the table's own code
 * (`markdown-table-part.ts`): while they are on the page, every one of them goes to the page's one
 * copy handler for framed tables (`registerFramedTables`), so a copy that covers one writes what it
 * shows wherever the selection starts, before the page's copy of references reads it. `children`
 * draws their controls, which load as a chunk of their own (`MarkdownTableFrame.tsx`).
 */
export function PaintedTableFrames({
  children,
  tables,
}: {
  readonly children: ReactNode;
  readonly tables: PaintedTables;
}): ReactNode {
  useLayoutEffect(
    () =>
      registerFramedTables(
        tables,
        () => tables.copies,
        () => tables.engine
      ),
    [tables]
  );
  return children;
}
