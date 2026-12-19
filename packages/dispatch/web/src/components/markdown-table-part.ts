/**
 * The code of a Markdown table's frame that a paint and an editor run as they draw: the frame's
 * DOM and its host, the table read off its node, the focus a repaint keeps in a frame, the copy
 * of the rows that show and the resting line. It is a chunk of its own, apart from the page's
 * first load, which loads with the Markdown engine and with the editor (`loadTablePart`,
 * `markdown-engine.ts`): a paint runs only once the engine is in and an editor builds only once
 * its library is, so each reads this part synchronously (`loadedTablePart`) and frames a table in
 * the same paint as it would with the code in the first load. The controls React draws into a
 * frame are a chunk of their own (`MarkdownTableFrame.tsx`, which `useRenderedMarkdown`'s
 * `tableFrames` loads), the frames of an editor's tables another (`editor-table-frames-part.tsx`),
 * and the sort and filter model another, loaded on a table's first use of it.
 */

export {
  frameControlParts,
  frameTables,
  serializerMarkingTables,
} from "./markdown-table-dom-host";
export {
  collectTables,
  focusedFrameControl,
  movedOutlets,
  registerFramedTables,
  restoreFrameFocus,
} from "./markdown-table-paint";
export { drawRestingLine } from "./markdown-table-resting-line";
