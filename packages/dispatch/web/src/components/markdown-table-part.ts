/**
 * The code of a Markdown table's frame that a paint and an editor run as they draw: the frame's
 * DOM and its host, the table read off its node, the focus a repaint keeps in a frame, the copy
 * of the rows that show, the resting line, and an editor's store of its tables. It is a chunk of
 * its own, apart from the page's first load, which loads with the Markdown engine and with the
 * editor (`loadTablePart`, `markdown-engine.ts`): a paint runs only once the engine is in and an
 * editor builds only once its library is, so each reads this part synchronously
 * (`loadedTablePart`) and frames a table in the same paint as it would with the code in the first
 * load. The controls React draws into a frame are a chunk of their own (`MarkdownTableFrame.tsx`,
 * which `useRenderedMarkdown` loads into `PaintedTableFrames`), the frames of an editor's tables
 * another (`editor-table-frames-part.tsx`, which `useEditorTableFrames` loads), and the sort and
 * filter model another, loaded on a table's first use of it. Their loaders stay out of this part:
 * what those chunks import reaches the engine, which loads this part, so a loader here would close
 * an import cycle.
 */

export { editorTableFrame } from "../features/doc/editor-table-store";
export {
  frameTables,
  opaqueFrameControls,
  serializerMarkingTables,
} from "./markdown-table-dom-host";
export { paintedTables } from "./markdown-table-paint";
export { PaintedTableFrames } from "./markdown-table-painted-frames";
