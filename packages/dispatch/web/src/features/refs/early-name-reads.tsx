/**
 * The names a body reads before the Markdown engine draws its links, found from the display tree
 * stored with the body or, where it has none, from its source, and the elements that make those
 * reads (`EarlyNameRead`, `EarlyNameReads`); and, by the same rules, the parties those links
 * draw (`textParties`), for a reader that names them without reading the links.
 */

import { type WordsPiece, wordsFormatting } from "@legion/contracts/dispatch-mentions";
import { type ReactNode, useContext, useMemo } from "react";

import { dispatchOrigins } from "../../api/origins";
import type { DisplayTree } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import {
  type CodeRange,
  codeRanges,
  isInCode,
  leadingMarkLength,
  type TextExtent,
} from "./code-ranges";
import type { RawHtml } from "./markdown-engine";
import { type InlineLink, inlineLinks } from "./party-references";
import {
  HeldReferenceNames,
  keepsLink,
  type LinkReading,
  linkReading,
  linkReadsLabel,
  linksReference,
  type ReferenceLinking,
  useLinkReads,
} from "./RefLink";
import { needsSpecSlug, useEarlyRoleRecords } from "./reference-target";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  nodeRouteFromHref,
  referenceRouteFromHref,
} from "./routes";
import { SEARCH_HIGHLIGHT_MARK } from "./search-highlight";
import { readTextReferences, type TextReference } from "./text-references";
import {
  bodyTextOf,
  CODE_BLOCKS,
  CODE_MARK,
  childrenOf,
  treeMarks,
  treePiece,
} from "./tree-fragment";
import type { TextReferences } from "./useTextReferences";

/** The reads of a body that reads no name before the engine draws its links: one shared value,
 *  so such a body answers the same empty list on every render instead of a fresh one each time. */
export const NO_EARLY_READS: readonly ReactNode[] = [];

/**
 * Which of a body's links its paint draws, and so which of their names are read before the
 * engine draws them (`earlyNameReads`):
 * - `every`: the links of every block, as a whole body, an inline body (`paintInlineMarkdown`)
 *   and a preview draw them;
 * - `none`: no link, for a body with no tree whose references were read from a text other than
 *   `markdown` (`MarkdownBody`'s `referenceText`), a whole field's, whose places say nothing of
 *   what this element draws.
 */
export type EarlyNames = "every" | "none";

/** What the link to one target reads (`useLinkReads`): the target's route, as the link pass reads
 *  its address, and whether the link names it by its label, which a link whose words its author
 *  wrote does not. */
interface EarlyRead {
  readonly labelled: boolean;
  readonly route: DispatchReferenceRoute;
}

/** What every link of a body reads, once for each target, keyed by the target's reference: two
 *  links to one target read it once, named by its label where either link is. */
type EarlyReads = Map<string, EarlyRead>;

function addRead(found: EarlyReads, read: EarlyRead | undefined): void {
  if (read === undefined) {
    return;
  }
  const key = buildDispatchReference(read.route);
  if (found.get(key)?.labelled !== true) {
    found.set(key, read);
  }
}

/** What a link the link pass reads as `read` reads, where it keeps the link (`keepsLink`); none
 *  where it draws its words instead. */
function keptRead(read: LinkReading | undefined): EarlyRead | undefined {
  return read === undefined || !keepsLink(read.route, read.reads)
    ? undefined
    : { labelled: linkReadsLabel(read.reads, read.route), route: read.route };
}

/** What the link the link pass wraps `reference` in reads, where the reference stands on its own
 *  and the link pass links it (`linksReference`), read as `collectReferenceAnchors` reads that
 *  link. Three are left to the links the engine draws: a bare key and a `#id`, which link only
 *  once the reads the reading waits on have answered, and an address with a short id still
 *  unresolved, whose item is read under the whole id once the reading names it. */
function standingRead(reference: TextReference, cited: ReadonlySet<string>): EarlyRead | undefined {
  if (
    reference.form !== "address" ||
    reference.unresolved ||
    reference.reference === undefined ||
    !linksReference(reference, cited)
  ) {
    return undefined;
  }
  return keptRead(
    linkReading(reference.reference, reference.text, { bare: true, formatting: "plain" })
  );
}

/** One anchor the paint draws for a link of a text block of a tree (`collectReferenceAnchors`):
 *  the run of the block's text nodes one link mark covers, which Proof's schema draws as one
 *  anchor whatever formatting it holds; its address as the anchor carries it; and whether it
 *  stands against another anchor of that address, or a hard break from one, which makes it a part
 *  of one link a hard break cuts, its words formatted in part (`adjoinsItsLink`). */
interface TreeAnchor {
  readonly address: string;
  readonly title: unknown;
  readonly pieces: WordsPiece[];
  text: string;
  end: number;
  adjoins: boolean;
}

/**
 * What the links of one text block of a tree (`children`) read, as the paint draws the block:
 * each anchor (`TreeAnchor`) read from its own words and their formatting, as
 * `collectReferenceAnchors` reads it (`linkReading`), and each text or raw-HTML node
 * (`bodyTextOf`) no link or code holds read by the link pass's own rule, one node at a time, as
 * it reads them (`linkifyDispatchRefs`). An address a leaf of the block carries a link of - a
 * picture or raw-HTML node inside a link - is read by no link here, since its anchor holds the
 * leaf, and nor is a reference standing in a block a search hit highlights, whose highlighted
 * runs the link pass reads across their nodes.
 */
function readTreeBlock(
  children: readonly DisplayTree[],
  { cited, facts }: ReferenceLinking,
  found: EarlyReads
): void {
  const anchors: TreeAnchor[] = [];
  const leafLinked = new Set<string>();
  const standing: string[] = [];
  let highlighted = false;
  for (const [index, child] of children.entries()) {
    const { link, names } = treeMarks(child);
    // The address the anchor carries: Proof's serializer trims it (`dispatchHrefAttribute`).
    const address = typeof link?.href === "string" ? link.href.trim() : undefined;
    const text = bodyTextOf(child);
    if (text === undefined || (child.type !== "text" && link !== undefined)) {
      if (address !== undefined) {
        leafLinked.add(address);
      }
      continue;
    }
    highlighted ||= names.includes(SEARCH_HIGHLIGHT_MARK);
    if (link === undefined) {
      if (!names.includes(CODE_MARK)) {
        standing.push(text);
      }
      continue;
    }
    if (address === undefined) {
      continue;
    }
    const last = anchors.at(-1);
    if (last?.end === index && last.address === address && last.title === link.title) {
      last.text += text;
      last.pieces.push(treePiece(names));
      last.end += 1;
      continue;
    }
    const adjoins =
      last?.address === address &&
      (last.end === index || (last.end === index - 1 && children[index - 1]?.type === "hardbreak"));
    if (adjoins) {
      last.adjoins = true;
    }
    anchors.push({
      address,
      adjoins,
      end: index + 1,
      pieces: [treePiece(names)],
      text,
      title: link.title,
    });
  }
  for (const { address, adjoins, pieces, text } of anchors) {
    if (!leafLinked.has(address)) {
      const formatting = adjoins ? "mixed" : wordsFormatting(pieces);
      addRead(found, keptRead(linkReading(address, text, { bare: false, formatting })));
    }
  }
  if (!highlighted) {
    for (const text of standing) {
      for (const reference of readTextReferences(text, facts).references) {
        addRead(found, standingRead(reference, cited));
      }
    }
  }
}

/** The nodes of Proof's schema that are text blocks, whose children are inline content: each is
 *  one of a body's blocks to the paint, which draws the links of each but a code block
 *  (`readTreeBlock`). */
const TEXT_BLOCKS: ReadonlySet<string> = new Set(["paragraph", "heading", ...CODE_BLOCKS]);

/**
 * What the links of a body drawn from `tree` read, as the paint draws them: those of every text
 * block (`readTreeBlock`), as the block paint and the inline paint (`paintInlineMarkdown`) both
 * draw each block's links. A code block reads nothing: the block paint links nothing in one, and
 * the inline paint draws its text inside a `<code>`, which the link pass leaves alone.
 */
function treeReads(tree: DisplayTree, linking: ReferenceLinking, found: EarlyReads): void {
  const walk = (node: DisplayTree): void => {
    const children = childrenOf(node) ?? [];
    if (!TEXT_BLOCKS.has(node.type) && !children.some((child) => child.type === "text")) {
      for (const child of children) {
        walk(child);
      }
      return;
    }
    if (!CODE_BLOCKS.has(node.type)) {
      readTreeBlock(children, linking, found);
    }
  };
  walk(tree);
}

/** A stretch of a text, `[start, end)`. */
interface Stretch {
  readonly start: number;
  readonly end: number;
}

/** Whether one of `stretches` holds the character at an offset: they are merged once, in order,
 *  and each offset is found by `isInCode`'s binary search. */
function holding(stretches: readonly Stretch[]): (at: number) => boolean {
  const merged: Stretch[] = [];
  for (const stretch of [...stretches].sort((one, other) => one.start - other.start)) {
    const last = merged.at(-1);
    if (last !== undefined && stretch.start <= last.end) {
      merged[merged.length - 1] = { end: Math.max(last.end, stretch.end), start: last.start };
    } else {
      merged.push(stretch);
    }
  }
  return (at) => isInCode(merged, at);
}

/** A blank line, from the line break that ends the line before it. */
const PARAGRAPH_END = /\n[ \t]*(?:\r?\n|$)/g;

/** Where the paragraph `at` stands in ends: at the blank line after it, or at the text's end. */
function paragraphEnd(markdown: string, at: number): number {
  PARAGRAPH_END.lastIndex = at;
  return PARAGRAPH_END.exec(markdown)?.index ?? markdown.length;
}

/** The front matter a text opens with, from its `---` or `+++` line to the line that closes it,
 *  or to the text's end where none does. */
const FRONT_MATTER =
  /^(?:---|\+\+\+)[ \t]*\r?\n(?:[\s\S]*?\n(?:---|\+\+\+|\.\.\.)[ \t]*(?=\r?\n|$)|[\s\S]*)/;

/**
 * The stretches of `markdown` the paint draws nothing of as the body's own text, and so no link
 * or reference in them reads: the front matter it opens with, drawn as code; each HTML comment
 * outside code where raw HTML is drawn as text (`rawHtml: "text"`), which draws as nothing, from
 * its `<!--` to its `-->`; and from each `]:` to the end of its paragraph, where a link reference
 * definition stands, which draws as nothing. An HTML comment with no end runs to the text's end.
 */
function unreadStretches(
  markdown: string,
  start: number,
  rawHtml: RawHtml,
  inCode: (at: number) => boolean
): Stretch[] {
  const found: Stretch[] = [];
  const frontMatter = FRONT_MATTER.exec(markdown.slice(start));
  if (frontMatter !== null) {
    found.push({ end: start + frontMatter[0].length, start });
  }
  if (rawHtml === "text") {
    for (let at = markdown.indexOf("<!--"); at >= 0; ) {
      if (inCode(at)) {
        at = markdown.indexOf("<!--", at + 4);
        continue;
      }
      const close = markdown.indexOf("-->", at + 4);
      const end = close < 0 ? markdown.length : close + 3;
      found.push({ end, start: at });
      at = markdown.indexOf("<!--", end);
    }
  }
  for (let at = markdown.indexOf("]:"); at >= 0; ) {
    const end = paragraphEnd(markdown, at);
    found.push({ end, start: at });
    at = markdown.indexOf("]:", end);
  }
  return found;
}

/** A line that holds nothing but spaces and tabs, from the start of the line. */
const BLANK_LINE = /[ \t]*(?:\r?\n|$)/y;

/**
 * The stretch of each bracket of `markdown`, from a `[` to the `]` outside code that closes it,
 * or to the end of its paragraph where none does: where a text defines a reference-style link,
 * the words in any bracket may be that link's (`[dispatch://…][n]`, `[dispatch://…][]`, or the
 * label alone), which the link pass reads no reference in. An escaped bracket opens and closes
 * nothing.
 */
function bracketStretches(markdown: string, inCode: (at: number) => boolean): Stretch[] {
  const found: Stretch[] = [];
  let depth = 0;
  let open = 0;
  for (let at = 0; at < markdown.length; at += 1) {
    const character = markdown.charAt(at);
    if (character === "\\") {
      at += 1;
    } else if (character === "\n") {
      BLANK_LINE.lastIndex = at + 1;
      if (depth > 0 && BLANK_LINE.test(markdown)) {
        found.push({ end: at, start: open });
        depth = 0;
      }
    } else if (character === "[") {
      if (depth === 0) {
        open = at;
      }
      depth += 1;
    } else if (character === "]" && depth > 0 && !inCode(at)) {
      depth -= 1;
      if (depth === 0) {
        found.push({ end: at + 1, start: open });
      }
    }
  }
  if (depth > 0) {
    found.push({ end: markdown.length, start: open });
  }
  return found;
}

/** The names of the typed blocks this build's block schema declares (`compiledBlockSchema`): a
 *  container directive of any other name is drawn as the text of its fence lines. */
const DECLARED_BLOCKS: ReadonlySet<string> = new Set(
  compiledBlockSchema.types.map((type) => type.name)
);

/** A container directive's opening fence, from the start of a line past the quote markers and
 *  list item markers it may stand in: three colons or more, a name, and the rest of the line. */
const DIRECTIVE_OPENER = /^(?:[ \t]*(?:>|(?:[-+*]|\d{1,9}[.)])[ \t]))*[ \t]*:{3,}([^\s[{]+)(.*)$/s;

/**
 * Whether each offset of `markdown` stands on the opening line of a container directive of a
 * block the block schema declares (`DECLARED_BLOCKS`) - `:::ask{…}`, `:::callout{kind="warning"
 * title="…"}` - which the engine reads as a typed block's name and attributes rather than as the
 * body's text: it draws some of them in a header of its own and drops the rest, a forged server
 * attribute among them. Such a line ends after the name, its `[label]` and its `{attributes}`;
 * one with anything after them opens no block, and its text is drawn and linked as any other.
 * The answer for a line is read once, for the first offset on it asked about.
 */
function directiveOpeners(markdown: string, from: number): (at: number) => boolean {
  let start = from;
  let end = -1;
  let opens = false;
  return (at) => {
    if (at < start || at > end) {
      start = Math.max(from, markdown.lastIndexOf("\n", at - 1) + 1);
      const next = markdown.indexOf("\n", at);
      end = next < 0 ? markdown.length : next;
      const opener = DIRECTIVE_OPENER.exec(markdown.slice(start, end));
      const rest = opener?.[2]?.trim() ?? "";
      opens =
        opener !== null &&
        DECLARED_BLOCKS.has(opener[1] ?? "") &&
        (rest === "" || (/^[[{]/.test(rest) && /[\]}]$/.test(rest)));
    }
    return opens;
  };
}

/** The route `href` names whichever way a link's words have it read - as text cites it
 *  (`referenceRouteFromHref`) or as a request names it (`nodeRouteFromHref`) - where the two
 *  agree, as they do for every reference inside the bounds the index keys; undefined where they
 *  do not, or where neither names one. */
function agreedRoute(href: string): DispatchReferenceRoute | undefined {
  const cited = referenceRouteFromHref(href);
  const named = nodeRouteFromHref(href);
  return cited === undefined ||
    named === undefined ||
    buildDispatchReference(cited) !== buildDispatchReference(named)
    ? undefined
    : named;
}

/** An address the link pass links where it stands as text (`linkifyDispatchRefs`), which the
 *  text reader reads only where it starts so (`@legion/contracts`'s `referenceSpans`): a
 *  `dispatch://` address or an `http(s)://` URL. A path is no such address. */
const STANDING_ADDRESS = /^(?:dispatch|https?):\/\//;

/** Characters of a link's address the parser reads as other characters - an escape, an entity -
 *  or that may end the table cell the link stands in. */
const RETYPED_ADDRESS = /[\\&|]/;

/** Characters of a link's words that may format them, escape or encode one of them, open a
 *  bracket or raw HTML inside them, end the table cell they stand in, or break their line. */
const TYPED_WORDS = /[*_~`\\&<[|\r\n]/;

/** An HTML comment, from its `<!--` to its `-->`, or to the text's end where none closes it. */
const HTML_COMMENT = /<!--[\s\S]*?(?:-->|$)/g;

/**
 * What the link the engine draws for the inline link `link` of `markdown` reads, as
 * `collectReferenceAnchors` reads it (`linkReading`), or undefined where it makes no read. The
 * parser draws some links as no link - inside raw HTML, or in a table cell a `|` ends - and
 * leaves their characters standing as text, where the link pass links only an address the text
 * reader reads (`STANDING_ADDRESS`), as text cites it: so a link to any other address, a path
 * among them, reads nothing here, and is left to the link the engine draws. Nor does an address
 * the parser reads otherwise than it is typed (`RETYPED_ADDRESS`), nor words that are blank once
 * their HTML comments are gone, which draw no link - the paint draws a comment as nothing - or
 * one of a space. Words that hold a character the parser may read as formatting, an escape or
 * markup (`TYPED_WORDS`) read as their author's words, which read no label, so never more than
 * the link reads whatever the parser makes of them; any other words read as they are typed,
 * which is how the parser draws them. Either way the route is the one both readings of the href
 * agree on (`agreedRoute`), so a link drawn as no link reads what the link pass reads of the
 * address it leaves standing.
 */
function inlineLinkRead(markdown: string, link: InlineLink): EarlyRead | undefined {
  const href = markdown.slice(link.addressStart, link.addressEnd);
  const words = markdown.slice(link.open + 1, link.wordsEnd);
  const route =
    RETYPED_ADDRESS.test(href) ||
    !STANDING_ADDRESS.test(href) ||
    words.replace(HTML_COMMENT, "").trim() === ""
      ? undefined
      : agreedRoute(href);
  if (route === undefined) {
    return undefined;
  }
  return TYPED_WORDS.test(words)
    ? keptRead({ reads: "words", route })
    : keptRead(linkReading(href, words, { bare: false, formatting: "plain" }));
}

/**
 * What the links of a body with no tree read, from `markdown` and the body's own reading of it
 * (`references.reading`): each inline link but a picture and a link a picture's caption holds
 * (`inlineLinkRead`), and each address standing on its own outside code and outside every link's
 * words, address and title (`standingRead`). Nothing is read on a container directive's opening
 * line (`directiveOpeners`), in a stretch the paint draws nothing of (`unreadStretches`), and,
 * where the text defines a reference-style link, in any bracket's words (`bracketStretches`).
 */
function markdownReads(
  markdown: string,
  { cited, reading }: TextReferences,
  rawHtml: RawHtml,
  found: EarlyReads,
  extent: TextExtent
): void {
  const start = extent.wholeText ? leadingMarkLength(markdown) : 0;
  let code: readonly CodeRange[] | undefined;
  const inCode = (at: number): boolean => {
    code ??= codeRanges(markdown, extent);
    return isInCode(code, at);
  };
  const unread = holding(unreadStretches(markdown, start, rawHtml, inCode));
  const onOpener = directiveOpeners(markdown, start);
  const links = markdown.includes("](") ? inlineLinks(markdown) : [];
  const spanOf = ({ close, open }: InlineLink): Stretch => ({ end: close, start: open });
  const inPicture = holding(links.filter((link) => link.picture).map(spanOf));
  for (const link of links) {
    if (!link.picture && !inPicture(link.open) && !unread(link.open) && !onOpener(link.open)) {
      addRead(found, inlineLinkRead(markdown, link));
    }
  }
  const inLink = holding([
    ...links.map(spanOf),
    ...(markdown.includes("]:") ? bracketStretches(markdown, inCode) : []),
  ]);
  for (const reference of reading.references) {
    if (
      !reference.inCode &&
      !inLink(reference.start) &&
      !unread(reference.start) &&
      !onOpener(reference.start)
    ) {
      addRead(found, standingRead(reference, cited));
    }
  }
}

/**
 * What every link of a body reads once the engine draws it, once for each target, found before
 * the engine is there by the link pass's own rules (`RefLink.tsx`): what `collectReferenceAnchors`
 * reads a link as (`linkReading`), whether it keeps it a link (`keepsLink`), and whether the link
 * pass links a reference standing on its own (`linksReference`), by the facts it links by
 * (`ReferenceLinking`). A read made here that no link makes would be one read too many, so
 * wherever the text cannot say what the paint draws nothing is read, and the link makes its own
 * reads once the engine draws it, as it did before.
 *
 * A body with a `tree` - a stored comment, message, ask question or excerpt - is painted from
 * that tree, which is here before the engine is, so its links are read from it (`treeReads`), as
 * the paint draws them: the parser has already read each link's words and formatting, resolved
 * each reference-style link, dropped each HTML comment where it read the body mode (one any other
 * mode keeps is a raw-HTML node, drawn and read as its characters) and set code and pictures
 * apart. A body with none is read from `markdown` (`markdownReads`).
 *
 * Left to the links the engine draws, and so to the reads they make then: a bare key and a `#id`,
 * and an address with a short id still unresolved (`standingRead`); what a typed block's header
 * draws from the block's attributes; and a picture's own link. In a body with a tree, also a link
 * a leaf stands in (a picture or raw-HTML node), and a reference standing in a block a search hit
 * highlights (`readTreeBlock`). In one with none, also a link to a path, or to any other address
 * that is no standing one, the label of a link whose words hold formatting or markup, a link
 * whose href the two readings of a reference name differently, past the bounds the index keys
 * (`inlineLinkRead`), and whatever else stands where the markdown alone cannot say what the paint
 * draws (`markdownReads`).
 */
function earlyNameReads(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  rawHtml: RawHtml,
  extent: TextExtent
): ReadonlyMap<string, EarlyRead> {
  const found: EarlyReads = new Map();
  if (tree === undefined) {
    markdownReads(markdown, references, rawHtml, found, extent);
  } else {
    treeReads(tree, references, found);
  }
  return found;
}

/** A party the links of a body draw by name: an agent's session or a role. */
export type TextParty = Extract<DispatchReferenceRoute, { kind: "agent-session" | "role" }>;

/** The parties of a body whose links draw none: one shared value. */
const NO_PARTIES: readonly TextParty[] = [];

/** What every address that names a party writes: a party's address is `dispatch://agent/<id>` or
 *  `dispatch://role/<token>` (`parseNodeReference`), and no dashboard page names one
 *  (`pageRoutes`). */
const PARTY_ADDRESS = /agent\/|role\//;

/**
 * The sessions and roles the links of a body drawn from `markdown` and `tree` name, each once,
 * found by the rules the body's own reads are found by (`earlyNameReads`), the same rules its
 * paint draws them by, so a party this names is one the body draws. It reads the text alone,
 * with the page's origins (`dispatchOrigins`) and the references the text cites as
 * `useTextReferences` collects them, and waits on no read. A party's address resolves with no
 * fact a read answers, so the reading that waits on the body's issue keys, question map and id
 * prefixes finds the same parties. `markdown` is a whole post body, read from its start
 * (`TextExtent.wholeText`); `rawHtml` is how the surface drawing it reads raw HTML, as the body's
 * own reads are handed it. A text that writes no party's address (`PARTY_ADDRESS`)
 * draws no party, and neither does the tree read from it, so it is not read at all: a reader
 * names the parties of a thousand cards' texts in the one task their list arrives in.
 *
 * It starts no read, where the body's own reads read each link's target (`EarlyNameRead`). So a
 * reader that names a body's parties before a card holding the body is drawn, and reads none of
 * the targets the body cites, names them by this (`ConversationScopeReads`).
 */
export function textParties(
  markdown: string,
  tree: DisplayTree | undefined,
  rawHtml: RawHtml
): readonly TextParty[] {
  if (!PARTY_ADDRESS.test(markdown)) {
    return NO_PARTIES;
  }
  const origins = dispatchOrigins();
  const extent = { wholeText: true };
  const reading = readTextReferences(markdown, { origins }, extent);
  const cited = new Set<string>();
  for (const reference of reading.references) {
    if (reference.reference !== undefined) {
      cited.add(reference.reference);
    }
  }
  const references = { cited, facts: { origins }, reading, written: reading };
  const parties: TextParty[] = [];
  for (const { route } of earlyNameReads(markdown, tree, references, rawHtml, extent).values()) {
    if (route.kind === "agent-session" || route.kind === "role") {
      parties.push(route);
    }
  }
  return parties;
}

/** The reads the link to one target makes once the engine draws it, made through the link's own
 *  hook (`useLinkReads`) in the commit that mounts the body, so the link finds each answered or
 *  still out and sends none of its own: under a host that names the link (`held`), its href
 *  alone, which it is mounted for only where that href reads anything (`needsSpecSlug`). Every
 *  link it stands in for writes an address of its target - one standing on its own, or a link
 *  the paint drew (`ReferenceAnchor.address`). It draws nothing. */
function EarlyNameRead({
  held,
  labelled,
  route,
}: EarlyRead & { readonly held: boolean }): ReactNode {
  useLinkReads(route, { address: true, held, labelled });
  return null;
}

/** The reads of a body's links (`earlyNameReads`) that an element makes (`EarlyNameRead`): under
 *  a host that names every reference, a link reads its href alone (`useLinkReads`), and only a
 *  pinned block of a spec's href reads anything (`needsSpecSlug`). */
function mountedEarlyReads(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  rawHtml: RawHtml,
  namesHeld: boolean,
  extent: TextExtent
): readonly (readonly [string, EarlyRead])[] {
  return [...earlyNameReads(markdown, tree, references, rawHtml, extent)].filter(
    ([, { route }]) => !namesHeld || needsSpecSlug(route)
  );
}

/** Each of `reads` as the element that makes it (`EarlyNameRead`). */
function readElements(
  reads: readonly (readonly [string, EarlyRead])[],
  namesHeld: boolean
): readonly ReactNode[] {
  return reads.length === 0
    ? NO_EARLY_READS
    : reads.map(([reference, { labelled, route }]) => (
        <EarlyNameRead
          held={namesHeld}
          key={`name:${reference}`}
          labelled={labelled}
          route={route}
        />
      ));
}

/** The reads of a body's links (`mountedEarlyReads`), each as the element that makes it
 *  (`EarlyNameRead`). The one list a body mounts in the commit that mounts it
 *  (`useRenderedMarkdown`) and a reader of a body not drawn yet mounts in its place
 *  (`EarlyNameReads`). */
export function earlyNameReadElements(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  rawHtml: RawHtml,
  namesHeld: boolean,
  extent: TextExtent = {}
): readonly ReactNode[] {
  return readElements(
    mountedEarlyReads(markdown, tree, references, rawHtml, namesHeld, extent),
    namesHeld
  );
}

/**
 * The reads a body's links make once the engine draws them, made by an element that draws
 * nothing, for a body whose own code has not arrived yet: exactly the reads the body makes as it
 * mounts, by its rules (`earlyNameReads`) and through each link's own hook (`EarlyNameRead`), so
 * the body mounted later finds each answered or still out and sends none of its own. Its caller
 * hands it what the body is drawn with: its text, its tree, its references
 * (`useTextReferences`), which links its paint draws, how it reads raw HTML and the issue its
 * record is on (`MarkdownBodyNames`, `MarkdownPreviewNames`). A role among those links starts
 * that issue's stored roles too, by the early registration rule (`useEarlyRoleRecords`).
 */
export function EarlyNameReads({
  earlyNames,
  issue,
  markdown,
  rawHtml,
  references,
  tree,
  wholeText = false,
}: {
  readonly earlyNames: EarlyNames;
  readonly issue: string | undefined;
  readonly markdown: string;
  readonly rawHtml: RawHtml;
  readonly references: TextReferences;
  readonly tree: DisplayTree | undefined;
} & TextExtent): ReactNode {
  const namesHeld = useContext(HeldReferenceNames) !== undefined;
  const reads = useMemo(
    () =>
      earlyNames === "none"
        ? []
        : mountedEarlyReads(markdown, tree, references, rawHtml, namesHeld, { wholeText }),
    [earlyNames, markdown, namesHeld, rawHtml, references, tree, wholeText]
  );
  useEarlyRoleRecords(
    reads.map(([, { route }]) => route),
    issue
  );
  return useMemo(() => readElements(reads, namesHeld), [namesHeld, reads]);
}
