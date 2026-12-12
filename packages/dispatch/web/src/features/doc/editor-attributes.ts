/** Shared document attributes: the multiline textbox root `createEditor` (`editor.ts`) names
 * "Document editor", and the completed-draw mark `ProofDocument` stamps on its article.
 * They live in a module of their own, importing nothing, so readers of the drawn document,
 * such as the margin's card stack (`card-stack.ts`), can use them without loading `editor.ts`,
 * `ProofDocument.tsx` or their dependencies, as `block-id.ts` does for a block's id. */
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
 * nothing about a block it has not reached yet. The Inbox's column (`inbox/PaneDocument.tsx`)
 * waits for this mark before treating a block not yet drawn as missing. The phone sidebar's
 * Review group checks the same mark before drawing its controls, within its existing bound.
 */
export const DOCUMENT_DRAWN_ATTRIBUTE = "data-document-drawn";
