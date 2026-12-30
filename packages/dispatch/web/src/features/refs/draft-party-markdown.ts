import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmTable } from "micromark-extension-gfm-table";

import { deliveryAddressOf } from "./party-mention";
import { linkAround, type PartyReference, partyReferenceCandidates } from "./party-references";

boundBlockNesting();

const bodyMarkdown = {
  extensions: [gfmFootnote(), gfmTable()],
  mdastExtensions: [gfmFootnoteFromMarkdown(), gfmTableFromMarkdown()],
};

export interface DraftParties {
  readonly targets: readonly string[];
  readonly named: boolean;
}

interface MarkdownNode {
  readonly type: string;
  readonly position?: {
    readonly start: { readonly offset?: number };
    readonly end: { readonly offset?: number };
  };
  readonly children?: readonly MarkdownNode[];
}

function bodyPartyRanges(body: string) {
  const ranges: { start: number; end: number }[] = [];
  const mark = body.startsWith("\uFEFF") ? 1 : 0;
  const visit = (node: MarkdownNode) => {
    switch (node.type) {
      case "blockquote":
      case "footnoteDefinition":
        return;
      case "paragraph":
      case "heading":
      case "tableCell": {
        const { start, end } = node.position ?? {};
        if (start?.offset !== undefined && end?.offset !== undefined) {
          ranges.push({ end: end.offset + mark, start: start.offset + mark });
        }
        return;
      }
      case "table": {
        const width = node.children?.[0]?.children?.length ?? 0;
        for (const row of node.children ?? []) {
          for (const cell of row.children?.slice(0, width) ?? []) visit(cell);
        }
        return;
      }
      default:
        for (const child of node.children ?? []) visit(child);
    }
  };
  try {
    visit(fromMarkdown(body.slice(mark), bodyMarkdown));
    return ranges;
  } catch {
    return [];
  }
}

function deliveredReferences(body: string, references: readonly PartyReference[]) {
  if (references.length === 0) return references;
  const ranges = bodyPartyRanges(body);
  let index = 0;
  return references.filter(({ start }) => {
    while (ranges[index] !== undefined && ranges[index].end <= start) index += 1;
    return ranges[index] !== undefined && ranges[index].start <= start;
  });
}

export function draftParties(
  body: string,
  candidates = partyReferenceCandidates(body)
): DraftParties {
  const targets: string[] = [];
  const seen = new Set<string>();
  let named = false;
  for (const found of deliveredReferences(body, candidates)) {
    named = true;
    const target = deliveryAddressOf(found.route);
    if (target === undefined || seen.has(target)) continue;
    seen.add(target);
    targets.push(target);
  }
  return { named, targets };
}

export function partyMentionSpan(
  body: string,
  target: string
): { end: number; start: number } | undefined {
  for (const found of deliveredReferences(body, partyReferenceCandidates(body))) {
    if (deliveryAddressOf(found.route) !== target) continue;
    return linkAround(body, found.start, found.end);
  }
  return undefined;
}
