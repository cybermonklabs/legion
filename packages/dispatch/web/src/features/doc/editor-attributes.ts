/** The attributes `createEditor` (`editor.ts`) sets on a document editor's root: a multiline
 * textbox named "Document editor". They live in a module of their own, importing nothing, so a
 * reader of the drawn document, such as the margin's card stack (`card-stack.ts`), names the
 * editor the same way without loading `editor.ts` and the dependencies it imports, as
 * `block-id.ts` does for a block's id. */
export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  "aria-placeholder": "In a list, Tab indents an item",
  role: "textbox",
} as const;

/** The selector of a drawn document editor's root, by the role and name `editorAttributes` set. */
export const EDITOR_SELECTOR = `[role="${editorAttributes.role}"][aria-label="${editorAttributes["aria-label"]}"]`;
