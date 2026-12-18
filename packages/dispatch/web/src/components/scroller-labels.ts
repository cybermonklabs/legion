/**
 * The names of boxes that scroll, as data: `SCROLLER_LABELS`, the accessible names a box that
 * scrolls its own content sideways carries while its content runs past its box, by what it
 * scrolls (a code block, a drawn diagram, a display formula, a table, and content of any other
 * kind), `HANDOFF_DATA_TEXT_LABEL`, the name of the box a handoff's JSON text is drawn in, and
 * `STAGED_DOCUMENT_LABEL`, the name of the box a row's editor scrolls in.
 *
 * Pure data with no React and no DOM: today's pages may hold this module, as they may not hold
 * `features/issue-page/page-words.ts` (`web/scripts/today-chunks.ts`).
 */
export const SCROLLER_LABELS = Object.freeze({
  code: "Code, scrolls sideways",
  content: "Content, scrolls sideways",
  diagram: "Diagram, scrolls sideways",
  formula: "Formula, scrolls sideways",
  table: "Table, scrolls sideways",
} as const);

/** What the box of a handoff's JSON text is named, wherever a handoff is drawn. */
export const HANDOFF_DATA_TEXT_LABEL = "Handoff data as JSON";

/**
 * What `EditorBox` names its box while the document in it is read-only (a closed issue's, or one
 * this build's schema is out of date for): its editor holds no caret, so the box is a region a
 * keyboard reader lands on to scroll the document.
 */
export const STAGED_DOCUMENT_LABEL = "Staged document";
