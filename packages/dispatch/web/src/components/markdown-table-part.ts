/**
 * The code of a Markdown table's frame that a paint and an editor run as they draw: the frame's
 * DOM and its host, the table read off its node, the copy of the rows that show and the resting
 * line. It is a chunk of its own, apart from the page's first load, which loads with the Markdown
 * engine and with the editor (`loadTablePart`, `markdown-engine.ts`): a paint runs only once the
 * engine is in and an editor builds only once its library is, so each reads this part
 * synchronously (`loadedTablePart`) and frames a table in the same paint as it would with the code
 * in the first load. The controls React draws into a frame are a chunk of their own
 * (`MarkdownTableFrame.tsx`, which `tableFrames` loads), and the sort and filter model another,
 * loaded on a table's first use of it.
 */

export { readMarkdownTable, readTableColumns } from "./markdown-table-cells";
export { copyFramedTables, withoutBlockIds } from "./markdown-table-copy";
export {
  domTableFrameHost,
  frameControlParts,
  frameTableElement,
  keepFrameControls,
  serializerMarkingTables,
  tableNodesOf,
} from "./markdown-table-dom-host";
export { drawRestingLine, restingLineIn } from "./markdown-table-resting-line";
