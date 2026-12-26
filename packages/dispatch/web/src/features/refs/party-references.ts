import { trimReference } from "@legion/contracts/reference-spans";
import { boundBlockNesting } from "@legion/proof-editor/block-nesting";
import { fromMarkdown } from "mdast-util-from-markdown";
import { gfmFootnoteFromMarkdown } from "mdast-util-gfm-footnote";
import { gfmTableFromMarkdown } from "mdast-util-gfm-table";
import { gfmFootnote } from "micromark-extension-gfm-footnote";
import { gfmTable } from "micromark-extension-gfm-table";

import { codeRanges } from "./code-ranges";
import { deliveryAddressOf } from "./party-mention";
import type { DispatchReferenceRoute, PartyRoute } from "./routes";
import { readTextReferences, type TextReference } from "./text-references";

boundBlockNesting();

const bodyMarkdown = {
  extensions: [gfmFootnote(), gfmTable()],
  mdastExtensions: [gfmFootnoteFromMarkdown(), gfmTableFromMarkdown()],
};

export function isPartyRoute(route: DispatchReferenceRoute): route is PartyRoute {
  return route.kind === "agent-session" || route.kind === "role" || route.kind === "person";
}

export interface DraftParties {
  readonly targets: readonly string[];
  readonly named: boolean;
}

interface MarkdownNode {
  readonly type: string;
  readonly position?: ReturnType<typeof fromMarkdown>["position"];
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

function deliveredReferences(body: string): readonly (TextReference & { route: PartyRoute })[] {
  const references = readTextReferences(body, {}, { wholeText: true }).references.filter(
    (ref): ref is TextReference & { route: PartyRoute } =>
      !ref.inCode && ref.route !== undefined && isPartyRoute(ref.route)
  );
  if (references.length === 0) return references;
  const ranges = bodyPartyRanges(body);
  let index = 0;
  return references.filter(({ start }) => {
    while (ranges[index] !== undefined && ranges[index].end <= start) index += 1;
    return ranges[index] !== undefined && ranges[index].start <= start;
  });
}

export function draftParties(body: string): DraftParties {
  const targets: string[] = [];
  const seen = new Set<string>();
  let named = false;
  for (const found of deliveredReferences(body)) {
    named = true;
    const target = deliveryAddressOf(found.route);
    if (target === undefined || seen.has(target)) continue;
    seen.add(target);
    targets.push(target);
  }
  return { named, targets };
}

export interface InlineLink {
  readonly open: number;
  readonly wordsEnd: number;
  readonly addressStart: number;
  readonly addressEnd: number;
  readonly close: number;
  readonly picture: boolean;
}

const BLANK_LINE_AFTER = /[ \t]*\n/y;

const ESCAPABLE = /^[!-/:-@[-`{-~]$/u;

interface TailStops {
  readonly filled: Int32Array;
  readonly bare: Int32Array;
  readonly angled: Int32Array;
  readonly closers: Readonly<Record<string, Int32Array>>;
  readonly opens: Int32Array;
  readonly blank: Int32Array;
}

function tailStops(body: string): TailStops {
  const length = body.length;
  const escaped = new Uint8Array(length + 1);
  for (let at = 0; at < length; at += 1) {
    if (body.charAt(at) === "\\" && ESCAPABLE.test(body.charAt(at + 1))) {
      escaped[at + 1] = 1;
      at += 1;
    }
  }
  const table = () => new Int32Array(length + 1).fill(length);
  const quote = table();
  const apostrophe = table();
  const parenthesis = table();
  const stops = {
    angled: table(),
    bare: table(),
    blank: table(),
    closers: { '"': quote, "'": apostrophe, ")": parenthesis },
    filled: table(),
    opens: table(),
  };
  stops.bare[length] = -1;
  const lower = new Int32Array(length + 1);
  const lowerOpen = new Int32Array(length + 1);
  let lowers = 1;
  lower[0] = length;
  let open = 0;
  let space = length;
  let lineBreak = length;
  let blankAfter = false;
  for (let at = length - 1; at >= 0; at -= 1) {
    const character = body.charAt(at);
    const plain = escaped[at] === 0;
    const after = at + 1;
    if (plain && character === "(") open -= 1;
    else if (plain && character === ")") open += 1;
    stops.filled[at] = character === " " || character === "\t" ? stops.filled[after] : at;
    stops.angled[at] = plain && "<>\n".includes(character) ? at : stops.angled[after];
    quote[at] = plain && character === '"' ? at : quote[after];
    apostrophe[at] = plain && character === "'" ? at : apostrophe[after];
    parenthesis[at] = plain && character === ")" ? at : parenthesis[after];
    stops.opens[at] = plain && character === "(" ? at : stops.opens[after];
    if (plain && character === "\n") {
      stops.blank[at] = blankAfter ? lineBreak : stops.blank[after];
      lineBreak = at;
      blankAfter = true;
    } else {
      stops.blank[at] = stops.blank[after];
      if (character !== " " && character !== "\t") blankAfter = false;
    }
    if (plain && character <= " ") space = at;
    while (lowers > 0 && lowerOpen[lowers - 1] >= open) lowers -= 1;
    const closes = lowers > 0 ? lower[lowers - 1] - 1 : length;
    stops.bare[at] = closes < space ? closes : space < length ? space : -1;
    lower[lowers] = at;
    lowerOpen[lowers] = open;
    lowers += 1;
  }
  return stops;
}

function pastSpace(body: string, stops: TailStops, at: number): number | undefined {
  const filled = stops.filled[at];
  if (body.charAt(filled) !== "\n") return filled;
  const next = stops.filled[filled + 1];
  return body.charAt(next) === "\n" ? undefined : next;
}

const TITLE_CLOSERS: Readonly<Record<string, string>> = { '"': '"', "'": "'", "(": ")" };

function linkTail(
  body: string,
  stops: TailStops,
  from: number
): Pick<InlineLink, "addressEnd" | "addressStart" | "close"> | undefined {
  const start = pastSpace(body, stops, from);
  if (start === undefined) return undefined;
  const angled = body.charAt(start) === "<";
  const addressStart = angled ? start + 1 : start;
  const addressEnd = angled ? stops.angled[addressStart] : stops.bare[addressStart];
  if (addressEnd < 0 || (angled && body.charAt(addressEnd) !== ">")) return undefined;
  const past = angled ? addressEnd + 1 : addressEnd;
  const spaced = pastSpace(body, stops, past);
  if (spaced === undefined) return undefined;
  const closer = spaced > past ? TITLE_CLOSERS[body.charAt(spaced)] : undefined;
  let at = spaced;
  if (closer !== undefined) {
    const closed = stops.closers[closer][spaced + 1];
    if (closed >= body.length || stops.blank[spaced + 1] < closed) return undefined;
    if (closer === ")" && stops.opens[spaced + 1] < closed) return undefined;
    const after = pastSpace(body, stops, closed + 1);
    if (after === undefined) return undefined;
    at = after;
  }
  return body.charAt(at) === ")" ? { addressEnd, addressStart, close: at + 1 } : undefined;
}

function readInlineLinks(body: string): readonly InlineLink[] {
  const code = codeRanges(body, { wholeText: true });
  const links: InlineLink[] = [];
  const openers: { at: number; picture: boolean }[] = [];
  let closedBelow = 0;
  let nextCode = 0;
  let stops: TailStops | undefined;
  let escaped = -1;
  for (let at = 0; at < body.length; at += 1) {
    while (nextCode < code.length && (code[nextCode]?.end ?? 0) <= at) nextCode += 1;
    const range = code[nextCode];
    if (range !== undefined && range.start <= at) {
      at = range.end - 1;
      continue;
    }
    const character = body.charAt(at);
    if (character === "\\" && ESCAPABLE.test(body.charAt(at + 1))) {
      at += 1;
      escaped = at;
    } else if (character === "\n") {
      BLANK_LINE_AFTER.lastIndex = at + 1;
      if (BLANK_LINE_AFTER.test(body)) {
        openers.length = 0;
        closedBelow = 0;
      }
    } else if (character === "[") {
      const picture = body.charAt(at - 1) === "!" && escaped !== at - 1;
      closedBelow = Math.min(closedBelow, openers.length);
      openers.push({ at, picture });
    } else if (character === "]") {
      const opener = openers.pop();
      const opens = opener !== undefined && (opener.picture || openers.length >= closedBelow);
      let tail: Pick<InlineLink, "addressEnd" | "addressStart" | "close"> | undefined;
      if (opens && body.charAt(at + 1) === "(") {
        stops ??= tailStops(body);
        tail = linkTail(body, stops, at + 2);
      }
      if (opener === undefined || tail === undefined) continue;
      links.push({ ...tail, open: opener.at, picture: opener.picture, wordsEnd: at });
      if (!opener.picture) closedBelow = openers.length;
      at = tail.close - 1;
    }
  }
  return links;
}

let lastRead: { readonly body: string; readonly links: readonly InlineLink[] } | undefined;

export function inlineLinks(body: string): readonly InlineLink[] {
  if (lastRead === undefined || lastRead.body !== body) {
    lastRead = { body, links: readInlineLinks(body) };
  }
  return lastRead.links;
}

function linkWithAddress(body: string, start: number, end: number): InlineLink | undefined {
  return inlineLinks(body).find(
    (link) =>
      link.addressStart === start &&
      start + trimReference(body.slice(start, link.addressEnd)).length === end
  );
}

function linkAround(body: string, start: number, end: number): { end: number; start: number } {
  const link = linkWithAddress(body, start, end);
  return link === undefined ? { end, start } : { end: link.close, start: link.open };
}

export interface WrittenLink {
  readonly picture: boolean;
  readonly markdown: string;
}

export function linkOf(
  body: string,
  reference: Pick<TextReference, "end" | "start">
): WrittenLink | undefined {
  const link = linkWithAddress(body, reference.start, reference.end);
  return link === undefined
    ? undefined
    : { markdown: body.slice(link.open, link.close), picture: link.picture };
}

export function inLinkWords(
  body: string,
  reference: Pick<TextReference, "end" | "start">
): boolean {
  return inlineLinks(body).some(
    (link) => link.open < reference.start && reference.end <= link.wordsEnd
  );
}

export function partyMentionSpan(
  body: string,
  target: string
): { end: number; start: number } | undefined {
  for (const found of deliveredReferences(body)) {
    if (deliveryAddressOf(found.route) !== target) continue;
    return linkAround(body, found.start, found.end);
  }
  return undefined;
}
