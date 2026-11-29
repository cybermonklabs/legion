/**
 * The accessible names a box that scrolls its own content sideways carries while its content runs
 * past its box, by what it scrolls: a code block, a drawn diagram, a table, and content of any
 * other kind (decision 317, dispatch://INFRA-5614).
 *
 * Pure data with no React and no DOM, so `features/issue-page/page-words.ts` imports it into
 * `CONTROL_LABELS` while staying data-only, `components/scroll-box-names.ts` names every scroller
 * in drawn words and `TableShell` from it, and `features/doc/editor.ts` hands it to
 * `@legion/proof-editor`.
 */
export const SCROLLER_LABELS = Object.freeze({
  code: "Code, scrolls sideways",
  content: "Content, scrolls sideways",
  diagram: "Diagram, scrolls sideways",
  table: "Table, scrolls sideways",
} as const);
