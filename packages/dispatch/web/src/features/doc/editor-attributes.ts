/** The attributes `createEditor` (`editor.ts`) sets on a document editor's root: a multiline
 * textbox named "Document editor". They live in a module of their own, importing nothing, so a
 * reader of the drawn document, such as the margin's card stack (`card-stack.ts`), names the
 * editor the same way without loading `editor.ts` and the dependencies it imports, as
 * `block-id.ts` does for a block's id. */
export const editorAttributes = {
  "aria-label": "Document editor",
  "aria-multiline": "true",
  role: "textbox",
} as const;

/** The selector of a drawn document editor's root, by the role and name `editorAttributes` set. */
export const EDITOR_SELECTOR = `[role="${editorAttributes.role}"][aria-label="${editorAttributes["aria-label"]}"]`;

/** The classes of the three boxes the editor's DOM is made of, from its root down to the element
 *  that holds the document's blocks: the root `constructProofEditor` marks, the box Milkdown puts
 *  the view in, and the view, which Milkdown, its theme and ProseMirror class. The view's list
 *  holds the classes a stylesheet lays the document out by, and leaves out the theme's colour
 *  classes. The editor's stylesheet and the app's rules for a document read these, so a text drawn
 *  in the same three boxes before its editor is built (`MarkdownBody`'s `editor` variant) is laid
 *  out as the editor lays it out. */
export const EDITOR_BOXES = {
  root: "proof-editor",
  container: "milkdown",
  view: "editor prose ProseMirror",
} as const;
