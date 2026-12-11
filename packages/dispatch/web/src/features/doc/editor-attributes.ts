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

/**
 * The mark `ProofDocument` stamps on its `<article>` once the editor has built every block.
 *
 * The build draws the document a batch of blocks at a time
 * (`@legion/proof-editor`'s `progressive-build.ts`), so a document already holding blocks says
 * nothing about a block it has not reached yet. A reader of the drawn document that has to tell
 * a block this document does not hold from one the build is still on its way to - the Inbox's
 * column, which falls back where the block it was opened at is not there
 * (`inbox/PaneDocument.tsx`) - waits for this mark before it decides.
 */
export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";
