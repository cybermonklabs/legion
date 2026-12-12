/** The attributes `createEditor` (`editor.ts`) sets on a document editor's root: a multiline
 * textbox named "Document editor". They live in a module of their own, importing nothing, so a
 * reader can name the editor without loading `editor.ts` and the dependencies it imports, as
 * `block-id.ts` does for a block's id. */
export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  role: "textbox",
} as const;
