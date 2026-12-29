export interface CitedBlock {
  readonly id: string;
  readonly type: string;
  readonly from: number;
  readonly to: number;
}

const LABELLED_TYPES: Readonly<Record<string, true>> = {
  check: true,
  plan_task: true,
  requirement: true,
};

function ownLabel(markdown: string): string | undefined {
  const lead = /^\*\*(.+?)\*\*/m.exec(markdown.replace(/^:::[^\n]*\n/, ""))?.[1];
  if (lead === undefined) return undefined;
  const label = lead.split(/\.(\s|$)/)[0]?.trim() ?? "";
  return label === "" ? undefined : label;
}

export function citationLabel(
  markdown: string,
  blocks: readonly CitedBlock[],
  blockId: string
): string {
  const ordered = [...blocks].sort((first, second) => first.from - second.from);
  const index = ordered.findIndex((block) => block.id === blockId);
  const cited = ordered[index];
  if (cited === undefined) return "block";
  if (LABELLED_TYPES[cited.type] === true) {
    const own = ownLabel(markdown.slice(cited.from, cited.to));
    if (own !== undefined) return own;
  }
  for (let at = index; at >= 0; at -= 1) {
    const block = ordered[at];
    if (block?.type !== "heading") continue;
    const text = markdown
      .slice(block.from, block.to)
      .replace(/^#+\s*/, "")
      .trim();
    if (text !== "") return text;
  }
  return "block";
}
