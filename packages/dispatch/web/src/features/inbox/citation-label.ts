/** How Define's citation names the block it cites: by
 *  what the block carries - its own label where it is a typed block with one, the bold lead of a
 *  requirement's or a check's first paragraph up to its first full stop ("R3" of
 *  "**R3. Flip audit.**"), else the text of the heading it stands under, and "block" only where
 *  it has neither. Only Define's citation reads it; every other reference keeps `shortForm`. */

/** One block of a document as its text read with blocks gives it: where its markdown runs, as a
 *  range of UTF-8 bytes of that markdown. */
export interface CitedBlock {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
}

/** The markdown of `block`, cut from `bytes`, the document's markdown as UTF-8. Its range counts
 *  UTF-8 bytes, which a string index, counting UTF-16 units, matches only before the first
 *  character outside ASCII. */
export function blockMarkdown(bytes: Uint8Array, block: CitedBlock): string {
  return new TextDecoder().decode(bytes.subarray(block.from, block.to));
}

/** The markdown of each block of `markdown`, cut at its range: as UTF-8 bytes (`blockMarkdown`)
 *  where the build creates math (`createsMath`, its schema's `mathCreatable`). A build that
 *  creates no math takes the same numbers as string indexes, so that what it draws does not depend
 *  on math. The flag is passed in, not read here, because the end-to-end specs load this module
 *  under Node, which cannot load the editor's display module. */
export function blockCutter(markdown: string, createsMath: boolean): (block: CitedBlock) => string {
  if (!createsMath) return (block) => markdown.slice(block.from, block.to);
  const bytes = new TextEncoder().encode(markdown);
  return (block) => blockMarkdown(bytes, block);
}

/** The typed blocks whose first paragraph opens with their own label. */
const LABELLED_TYPES: Readonly<Record<string, true>> = {
  check: true,
  plan_task: true,
  requirement: true,
};

/** The bold lead of a typed block's first paragraph up to its first full stop, or undefined
 *  where the paragraph opens with no bold. */
function ownLabel(markdown: string): string | undefined {
  const lead = /^\*\*(.+?)\*\*/m.exec(markdown.replace(/^:::[^\n]*\n/, ""))?.[1];
  if (lead === undefined) return undefined;
  const label = lead.split(/\.(\s|$)/)[0]?.trim() ?? "";
  return label === "" ? undefined : label;
}

/** The label of the block `blockId` of `markdown`, whose blocks are `blocks`, cut as a build
 *  that does or does not create math cuts them (`blockCutter`). */
export function citationLabel(
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string,
  createsMath: boolean
): string {
  const ordered = [...blocks].sort((first, second) => first.from - second.from);
  const index = ordered.findIndex((block) => block.id === blockId);
  const cited = ordered[index];
  if (cited === undefined) return "block";
  const cut = blockCutter(markdown, createsMath);
  if (LABELLED_TYPES[cited.type] === true) {
    const own = ownLabel(cut(cited));
    if (own !== undefined) return own;
  }
  for (let at = index; at >= 0; at -= 1) {
    const block = ordered[at];
    if (block?.type !== "heading") continue;
    const text = cut(block)
      .replace(/^#+\s*/, "")
      .trim();
    if (text !== "") return text;
  }
  return "block";
}
