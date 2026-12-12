import type { ProseMirrorNode } from "@legion/proof-editor/display";

import type { MarkdownEngine } from "../refs/markdown-engine";

/** How Define's citation names the block it cites: by
 *  what the block carries - its own label where it is a typed block with one, the bold lead of a
 *  requirement's or a check's first paragraph up to its first full stop ("R3" of
 *  "**R3. Flip audit.**"), else the text of the heading it stands under, and "block" only where
 *  it has neither. Only Define's citation reads it; every other reference keeps `shortForm`.
 *
 *  Each block's words are read by the one parser (`MarkdownEngine.read`, the server's display
 *  read) from the block's own text, where the document's blocks say it runs: the stored text
 *  carries no block id on a heading or a paragraph, so its tree cannot say which node a block is. */

/** One block of a document as its text read with blocks gives it: where its markdown runs. */
export interface CitedBlock {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
}

/** The typed blocks whose first paragraph opens with their own label. */
const LABELLED_TYPES: Readonly<Record<string, true>> = {
  check: true,
  plan_task: true,
  requirement: true,
};

/** The words of the bold run `paragraph` opens with, or undefined where it opens with no bold. */
function boldLead(paragraph: ProseMirrorNode): string | undefined {
  let lead = "";
  for (let index = 0; index < paragraph.childCount; index += 1) {
    const child = paragraph.child(index);
    if (!child.isText || !child.marks.some((mark) => mark.type.name === "strong")) break;
    lead += child.text ?? "";
  }
  return lead === "" ? undefined : lead;
}

/** The bold lead of the first paragraph of the typed block `block` that opens with one, up to its
 *  first full stop, or undefined where none does. */
function ownLabel(block: ProseMirrorNode | null): string | undefined {
  let lead: string | undefined;
  block?.forEach((child) => {
    if (lead === undefined && child.type.name === "paragraph") lead = boldLead(child);
  });
  if (lead === undefined) return undefined;
  const label = lead.split(/\.(\s|$)/)[0]?.trim() ?? "";
  return label === "" ? undefined : label;
}

/** The label of the block `blockId` of `markdown`, whose blocks are `blocks`, read by `engine`. */
export function citationLabel(
  engine: MarkdownEngine,
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string
): string {
  const ordered = [...blocks].sort((first, second) => first.from - second.from);
  const index = ordered.findIndex((block) => block.id === blockId);
  const cited = ordered[index];
  if (cited === undefined) return "block";
  if (LABELLED_TYPES[cited.type] === true) {
    const own = ownLabel(engine.read(markdown.slice(cited.from, cited.to))?.firstChild ?? null);
    if (own !== undefined) return own;
  }
  for (let at = index; at >= 0; at -= 1) {
    const block = ordered[at];
    if (block?.type !== "heading") continue;
    const text = engine.read(markdown.slice(block.from, block.to))?.textContent.trim() ?? "";
    if (text !== "") return text;
  }
  return "block";
}
