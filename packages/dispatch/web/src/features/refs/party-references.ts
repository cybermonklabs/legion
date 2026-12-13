import { trimReference } from "@legion/contracts/reference-spans";

import { loadedEngine } from "./engine-state";
import type { MarkdownEngine } from "./markdown-engine";
import { deliveryAddressOf } from "./party-mention";
import type { DispatchReferenceRoute, PartyRoute } from "./routes";
import { textSyntax, walkSyntax } from "./syntax-tree";
import { readTextReferences, type TextReference } from "./text-references";

/**
 * Who a draft addresses, read out of its own words. A mention is a reference:
 * the party is written into the text as a link whose words are the mention sign and its name and
 * whose address names it, and nothing at all is kept beside the text. So every surface that asks
 * who a draft names - the delivery chips under a box, the composer's delivery notices, whether a
 * typed `/btw` is a command, and the request Send makes - asks here, and this asks the one reader
 * of what a text cites (`readTextReferences`), the twin of the server's own. What the writer is
 * told and what the server will read can therefore never be two readings of the same draft. The
 * server reads the address alone, never a link's words, so the words decide only what a reader
 * sees (`@legion/contracts`'s `referenceReading`).
 *
 * A party reference a code context holds - a fenced code block, an indented code block or a code
 * span (`TextReference.inCode`) - names nobody, as the server reads it
 * (`api.commentPartiesOf`): a draft writing one is showing the address rather than addressing
 * its party, which is how every renderer of the record draws it. So it is no target, it makes no
 * draft one that names somebody, and the composer leaves a typed `/btw` in front of it the
 * reader's own first word. The same party named outside code is named by that occurrence, and a
 * worded link's address (`[@Planner](dispatch://agent/...)`) is no code context at all.
 */

/** Whether a reference names a party: an agent's session, a role, or a person. */
export function isPartyRoute(route: DispatchReferenceRoute): route is PartyRoute {
  return route.kind === "agent-session" || route.kind === "role" || route.kind === "person";
}

/** What a draft's text says about who it addresses. */
export interface DraftParties {
  /** Every delivering party the text names, in the order it names them and each once: who the
   *  write is delivered to, and what the delivery notices are drawn from. */
  readonly targets: readonly string[];
  /** Whether the text names a party at all, a person among them. Nothing is delivered to a
   *  person, but naming one is still addressing somebody: it is what makes a typed `/btw` the
   *  command it looks like rather than the reader's own first word. */
  readonly named: boolean;
}

/** The parties `body` names, each as the reference naming it stands in the text: a party
 *  written in a code context names nobody and is neither. `body` is a draft, the whole text the
 *  write stores, so it is read as one (`TextExtent.wholeText`), as the server will read it. */
export function draftParties(body: string): DraftParties {
  const targets: string[] = [];
  const seen = new Set<string>();
  let named = false;
  for (const found of readTextReferences(body, {}, { wholeText: true }).references) {
    const route = found.route;
    if (found.inCode || route === undefined || !isPartyRoute(route)) continue;
    named = true;
    const target = deliveryAddressOf(route);
    if (target === undefined || seen.has(target)) continue;
    seen.add(target);
    targets.push(target);
  }
  return { named, targets };
}

/** One inline link a text writes - `[words](address "title")` - as offsets into it: its `[`, the
 *  `]` its words end at, its address without the angle brackets it may stand in, and one past its
 *  `)`; `picture` where a `!` before the `[` makes it a picture's syntax (`![caption](address)`),
 *  which a renderer draws as the picture rather than as a link. */
export interface InlineLink {
  readonly open: number;
  readonly wordsEnd: number;
  readonly addressStart: number;
  readonly addressEnd: number;
  readonly close: number;
  readonly picture: boolean;
}

/**
 * Every inline link `body` writes, in the order their words close, from the one parser's syntax
 * tree. The parse records where each link's words end and where its destination stands from its
 * own tokens (`SyntaxFacts.resource`), so a link's bracket pairing, escapes, containers, code and
 * title are read once, by the parser that draws it. `body` is a whole text read from its start - a
 * draft, or a window `headRefs` cuts from a text's start - so it is read past the byte order mark
 * it may start with (`TextExtent.wholeText`), and each offset is one into `body` as given.
 */
function readInlineLinks(body: string, engine: MarkdownEngine): readonly InlineLink[] {
  const syntax = textSyntax(engine, body, { wholeText: true });
  if (syntax === undefined) return [];
  const { root, shift } = syntax;
  const links: InlineLink[] = [];
  walkSyntax(root, (node) => {
    const resource = node.data?.resource;
    const start = node.position?.start.offset;
    const close = node.position?.end.offset;
    if (resource !== undefined && start !== undefined && close !== undefined) {
      const picture = node.type === "image";
      links.push({
        addressEnd: resource.destination.end + shift,
        addressStart: resource.destination.start + shift,
        close: close + shift,
        open: start + shift + (picture ? 1 : 0),
        picture,
        wordsEnd: resource.labelEnd + shift,
      });
    }
    return true;
  });
  return links.sort((one, other) => one.wordsEnd - other.wordsEnd);
}

/** The last text `inlineLinks` read, and the links it found there. */
let lastRead: { readonly body: string; readonly links: readonly InlineLink[] } | undefined;

/** Every inline link `body` writes (`readInlineLinks`). A draft's pills ask about each reference
 *  of one text in turn (`linkOf`, `inLinkWords`), so the text last read is read once, not once
 *  for every reference it holds. */
export function inlineLinks(body: string): readonly InlineLink[] {
  const engine = loadedEngine();
  if (engine === undefined) return [];
  if (lastRead === undefined || lastRead.body !== body) {
    lastRead = { body, links: readInlineLinks(body, engine) };
  }
  return lastRead.links;
}

/** The inline link whose address, trimmed as the shared span reader trims it, stands at `[start, end)`. */
function linkWithAddress(body: string, start: number, end: number): InlineLink | undefined {
  return inlineLinks(body).find(
    (link) =>
      link.addressStart === start &&
      start + trimReference(body.slice(start, link.addressEnd)).length === end
  );
}

/** `[start, end)` widened over the inline link that wraps it, where one does. A mention's
 *  address is only half of what a reader sees, so a caller taking one out of the text must take
 *  its words with it rather than leave `[@Planner](` behind. */
function linkAround(body: string, start: number, end: number): { end: number; start: number } {
  const link = linkWithAddress(body, start, end);
  return link === undefined ? { end, start } : { end: link.close, start: link.open };
}

/** The inline link `body` writes a reference's address in: the link's own Markdown, from the
 *  `[` that opens its words to the `)` that closes its address, which a reader of its words
 *  parses (`parsed-references.ts`'s `parsedLinkWords`) rather than reads out of the characters,
 *  and whether it is a picture's syntax (`![caption](address)`), which a renderer draws as the
 *  picture rather than as a link. */
export interface WrittenLink {
  readonly picture: boolean;
  readonly markdown: string;
}

/** The inline link whose address `reference` is (`WrittenLink`), or undefined where the
 *  reference stands on its own: what a draft's pill reads, as the rendered record reads the
 *  same text. */
export function linkOf(
  body: string,
  reference: Pick<TextReference, "end" | "start">
): WrittenLink | undefined {
  const link = linkWithAddress(body, reference.start, reference.end);
  return link === undefined
    ? undefined
    : { markdown: body.slice(link.open, link.close), picture: link.picture };
}

/** Whether `reference` stands in an inline link's words rather than on its own or as a link's
 *  address: `CORE-1` in `[see CORE-1 here](https://x)`, and in `[CORE-1](dispatch://CORE-2)`,
 *  whose address `CORE-2` is not in its words. The renderer links no reference there - its link
 *  pass reads no text a link, a code span or a code block holds (`RefLink.tsx`'s
 *  `excludedRefAncestorTags` and `linkPassReads`), and a link's words are text its `<a>` holds -
 *  so what reads a draft as the record will be drawn, a draft's pills among them, links none
 *  there either. */
export function inLinkWords(
  body: string,
  reference: Pick<TextReference, "end" | "start">
): boolean {
  return inlineLinks(body).some(
    (link) => link.open < reference.start && reference.end <= link.wordsEnd
  );
}

/** Where `body` first mentions the party at `target`, taken whole - the link's words with its
 *  address - or undefined where it never does. A reference a code context holds mentions
 *  nobody, so none is found there: the one caller takes the mention it finds out of the draft
 *  (`seededDraft`), and the text inside a fence is the reader's own, not an address this
 *  channel owes. Where the link is and where code is are the engine's answers, so before it has
 *  loaded no mention is found, and the draft keeps its words rather than losing half a link.
 *  `body` is that draft, read as the whole text it is (`TextExtent.wholeText`). */
export function partyMentionSpan(
  body: string,
  target: string
): { end: number; start: number } | undefined {
  if (loadedEngine() === undefined) return undefined;
  for (const found of readTextReferences(body, {}, { wholeText: true }).references) {
    const route = found.route;
    if (
      found.inCode ||
      route === undefined ||
      !isPartyRoute(route) ||
      deliveryAddressOf(route) !== target
    ) {
      continue;
    }
    return linkAround(body, found.start, found.end);
  }
  return undefined;
}
