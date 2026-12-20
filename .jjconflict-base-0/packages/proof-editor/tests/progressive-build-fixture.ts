// What the rows of `progressive-build.test.ts` and `progressive-build-host.test.ts` share: the
// document they build, and what they read the editor, the Yjs document and each batch by.
import * as Y from "yjs";

/** Blocks enough that the build takes several batches: the first takes eight and each one after
 *  it is sized by what the one before cost, growing fourfold at most. */
export const BLOCKS = 160;

/** The words the paragraph at `index` of the generated document is made of. */
export function paragraph(index: number): string {
  return `Paragraph ${index} of the ledger.`;
}

/** A document of `blocks` paragraphs, each with words of its own so a test can name one. */
export function paragraphs(blocks: number): string {
  return `${Array.from({ length: blocks }, (_, index) => paragraph(index)).join("\n\n")}\n`;
}

/** The blocks the editor's root holds, at whatever depth. */
export function blocksBuilt(root: HTMLElement): number {
  return root.querySelectorAll("[data-block-id]").length;
}

/** The characters `node` holds, read off Yjs: a text's own inserts, and what everything under
 *  an element or a fragment holds. Stripping tags out of a `toString()` answers with text that
 *  is not the text, since the serialization spells a block's own `<script>` the way it spells
 *  the block, and a row would then pass on a document it never read. */
export function textOf(node: Y.XmlFragment | Y.XmlText | Y.XmlHook): string {
  if (node instanceof Y.XmlText) {
    const delta = node.toDelta() as { insert?: unknown }[];
    return delta.map(({ insert }) => (typeof insert === "string" ? insert : "")).join("");
  }
  // A `Y.XmlElement` is a `Y.XmlFragment`, so this arm is both.
  return node instanceof Y.XmlFragment ? node.toArray().map(textOf).join("") : "";
}

/** The text of every top-level block of the Yjs document. */
export function everyBlockText(fragment: Y.XmlFragment): string[] {
  return fragment.toArray().map(textOf);
}

/** What one batch told the host: the ids it was about to build, how many blocks the editor held
 *  when it said so, and how many it held once they were in. */
export interface Batch {
  readonly after: number;
  readonly before: number;
  readonly ids: readonly string[];
}
