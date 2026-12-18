/** The attributes `createEditor` (`editor.ts`) sets on a document editor's root: a multiline
 * textbox named "Document editor". They live in a module of their own, importing nothing, so a
 * reader can name the editor without loading `editor.ts` and the dependencies it imports, as
 * `block-id.ts` does for a block's id. */
export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  role: "textbox",
} as const;

/** The selector of a drawn document editor's root, by the role and name `editorAttributes` set,
 *  which the document links e2e (`e2e/doc-links-page.ts`) reads the editor by. */
export const EDITOR_SELECTOR = `[role="${editorAttributes.role}"][aria-label="${editorAttributes["aria-label"]}"]`;
