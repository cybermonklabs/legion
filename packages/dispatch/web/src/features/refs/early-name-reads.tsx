/**
 * The names a body reads before the Markdown engine draws its links, found from the display tree
 * stored with the body or, where it has none, from its source, and the elements that make those
 * reads (`EarlyNameRead`, `EarlyNameReads`).
 */

import { type WordsPiece, wordsFormatting } from "@legion/contracts/dispatch-mentions";
import { type ReactNode, useContext, useMemo } from "react";

import type { DisplayTree } from "../../api/types";
import { compiledBlockSchema } from "../doc/schema";
import { type CodeRange, codeRanges, isInCode } from "./code-ranges";
import type { RawHtml } from "./markdown-engine";
import { type InlineLink, inlineLinks } from "./party-references";
import {
  HeldReferenceNames,
  keepsLink,
  type LinkReading,
  linkReading,
  linksReference,
  type ReferenceLinking,
  useLinkReads,
} from "./RefLink";
import { needsSpecSlug } from "./reference-target";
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
 * - `every`: the links of every block, as a whole body and a preview draw them;
 * - `first`: those of the first text block alone, as `MarkdownBody`'s inline variant draws it
 *   (`paintInline`), which draws every later block as its plain words, a link's words among them
 *   and its address left out;
 * - `none`: no link, for a body with no tree whose references were read from a text other than
 *   `markdown` (`MarkdownBody`'s `referenceText`), a whole field's, whose places say nothing of
 *   what this element draws.
 */
export type EarlyNames = "every" | "first" | "none";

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
    : { labelled: read.reads !== "words", route: read.route };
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
 *  one of a body's blocks to `paintInline` (`flattenInline`). */
const TEXT_BLOCKS: ReadonlySet<string> = new Set(["paragraph", "heading", ...CODE_BLOCKS]);

/**
 * What the links of a body drawn from `tree` read, as the paint draws them (`readTreeBlock`): in
 * every text block where `drawn` is `every`, and where it is `first`, in the first one, as
 * `paintInline` draws it, and in the plain words it draws every later one as - a block's text
 * outside its code spans, joined (`plainTextExcludingCode`) - read whole by the link pass's own
 * rule, as the one text node they are. A code block is left to the links the engine draws: the
 * block paint links nothing in one, but the inline paint draws a first one's text with no
 * `<code>` around it, and a later one's text among the plain words, where the link pass links
 * each address the body cites.
 */
function treeReads(
  tree: DisplayTree,
  linking: ReferenceLinking,
  drawn: Exclude<EarlyNames, "none">,
  found: EarlyReads
): void {
  let head = true;
  const later: string[] = [];
  const walk = (node: DisplayTree): void => {
    const children = childrenOf(node) ?? [];
    if (!TEXT_BLOCKS.has(node.type) && !children.some((child) => child.type === "text")) {
      for (const child of children) {
        walk(child);
      }
      return;
    }
    const first = head;
    head = false;
    if (CODE_BLOCKS.has(node.type)) {
      return;
    }
    if (drawn === "every" || first) {
      readTreeBlock(children, linking, found);
      return;
    }
    const words = children
      .filter(
        (child) => typeof child.text === "string" && !treeMarks(child).names.includes(CODE_MARK)
      )
      .map((child) => child.text)
      .join("")
      .trim();
    if (words !== "") {
      later.push(words);
    }
  };
  walk(tree);
  if (later.length > 0) {
    for (const reference of readTextReferences(` ${later.join(" ")}`, linking.facts).references) {
      addRead(found, standingRead(reference, linking.cited));
    }
  }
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
  rawHtml: RawHtml,
  inCode: (at: number) => boolean
): Stretch[] {
  const found: Stretch[] = [];
  const frontMatter = FRONT_MATTER.exec(markdown);
  if (frontMatter !== null) {
    found.push({ end: frontMatter[0].length, start: 0 });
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
function directiveOpeners(markdown: string): (at: number) => boolean {
  let start = 0;
  let end = -1;
  let opens = false;
  return (at) => {
    if (at < start || at > end) {
      start = markdown.lastIndexOf("\n", at - 1) + 1;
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

/** Blank lines before a text's first block. */
const LEADING_BLANK_LINES = /^(?:[ \t]*\r?\n)*/;

/** A line that may open a block other than a paragraph, or interrupt one: a heading, a quote, a
 *  list item, a fence, raw HTML, a typed block, a table, a definition, a thematic break or a
 *  heading's underline, or an indented line of code. */
const BLOCK_LINE =
  /^(?: {4}|\t| {0,3}(?:[#>|<]|[-+*](?:[ \t\r]|$)|\d{1,9}[.)](?:[ \t\r]|$)|`{3}|~{3}|:{3}|\[[^\]]*\]:|[-*_=+][-*_=+ \t\r]*$))/;

/** Where the first block of `markdown` ends, where that block is certainly a paragraph: one
 *  whose lines none may open another block (`BLOCK_LINE`) and that holds no `|`, which may make
 *  it a table. Undefined for any other first block. */
function firstParagraphEnd(markdown: string): number | undefined {
  const start = LEADING_BLANK_LINES.exec(markdown)?.[0].length ?? 0;
  const end = paragraphEnd(markdown, start);
  const paragraph = markdown.slice(start, end);
  return paragraph.includes("|") || paragraph.split("\n").some((line) => BLOCK_LINE.test(line))
    ? undefined
    : end;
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
 * Where `drawn` is `first`, only the first block is read, and only where it is certainly a
 * paragraph (`firstParagraphEnd`): the plain words the inline paint draws every later block as
 * join the block's nodes as the markdown does not show.
 */
function markdownReads(
  markdown: string,
  { cited, reading }: TextReferences,
  drawn: Exclude<EarlyNames, "none">,
  rawHtml: RawHtml,
  found: EarlyReads
): void {
  const end = drawn === "every" ? markdown.length : firstParagraphEnd(markdown);
  if (end === undefined) {
    return;
  }
  let code: readonly CodeRange[] | undefined;
  const inCode = (at: number): boolean => {
    code ??= codeRanges(markdown);
    return isInCode(code, at);
  };
  const unread = holding(unreadStretches(markdown, rawHtml, inCode));
  const onOpener = directiveOpeners(markdown);
  const links = markdown.includes("](") ? inlineLinks(markdown) : [];
  const spanOf = ({ close, open }: InlineLink): Stretch => ({ end: close, start: open });
  const inPicture = holding(links.filter((link) => link.picture).map(spanOf));
  for (const link of links) {
    if (
      !link.picture &&
      link.close <= end &&
      !inPicture(link.open) &&
      !unread(link.open) &&
      !onOpener(link.open)
    ) {
      addRead(found, inlineLinkRead(markdown, link));
    }
  }
  const inLink = holding([
    ...links.map(spanOf),
    ...(markdown.includes("]:") ? bracketStretches(markdown, inCode) : []),
  ]);
  for (const reference of reading.references) {
    if (
      reference.start < end &&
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
 * draws from the block's attributes; a code block, whose text the inline paint draws with no
 * `<code>` around it (`treeReads`); and a picture's own link. In a body with a tree, also a link
 * a leaf stands in (a picture or raw-HTML node), and a reference standing in a block a search hit
 * highlights (`readTreeBlock`). In one with none, also a link to a path, or to any other address
 * that is no standing one, the label of a link whose words hold formatting or markup, a link
 * whose href the two readings of a reference name differently, past the bounds the index keys
 * (`inlineLinkRead`), every block of an inline body after its first, and whatever else stands
 * where the markdown alone cannot say what the paint draws (`markdownReads`).
 */
function earlyNameReads(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  drawn: Exclude<EarlyNames, "none">,
  rawHtml: RawHtml
): ReadonlyMap<string, EarlyRead> {
  const found: EarlyReads = new Map();
  if (tree === undefined) {
    markdownReads(markdown, references, drawn, rawHtml, found);
  } else {
    treeReads(tree, references, drawn, found);
  }
  return found;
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

/** The reads of a body's links (`earlyNameReads`), each as the element that makes it
 *  (`EarlyNameRead`): under a host that names every reference, a link reads its href alone
 *  (`useLinkReads`), and only a pinned block of a spec's href reads anything (`needsSpecSlug`).
 *  The one list a body mounts in the commit that mounts it (`useRenderedMarkdown`) and a reader
 *  of a body not drawn yet mounts in its place (`EarlyNameReads`). */
export function earlyNameReadElements(
  markdown: string,
  tree: DisplayTree | undefined,
  references: TextReferences,
  drawn: Exclude<EarlyNames, "none">,
  rawHtml: RawHtml,
  namesHeld: boolean
): readonly ReactNode[] {
  const reads: ReactNode[] = [];
  const found = earlyNameReads(markdown, tree, references, drawn, rawHtml);
  for (const [reference, { labelled, route }] of found) {
    if (!namesHeld || needsSpecSlug(route)) {
      reads.push(
        <EarlyNameRead
          held={namesHeld}
          key={`name:${reference}`}
          labelled={labelled}
          route={route}
        />
      );
    }
  }
  return reads.length === 0 ? NO_EARLY_READS : reads;
}

/**
 * The reads a body's links make once the engine draws them, made by an element that draws
 * nothing, for a body whose own code has not arrived yet: exactly the reads the body makes as it
 * mounts, by its rules (`earlyNameReads`) and through each link's own hook (`EarlyNameRead`), so
 * the body mounted later finds each answered or still out and sends none of its own. Its caller
 * hands it what the body is drawn with: its text, its tree, its references
 * (`useTextReferences`), which links its paint draws and how it reads raw HTML
 * (`MarkdownBodyNames`, `MarkdownPreviewNames`).
 */
export function EarlyNameReads({
  earlyNames,
  markdown,
  rawHtml,
  references,
  tree,
}: {
  readonly earlyNames: EarlyNames;
  readonly markdown: string;
  readonly rawHtml: RawHtml;
  readonly references: TextReferences;
  readonly tree: DisplayTree | undefined;
}): ReactNode {
  const namesHeld = useContext(HeldReferenceNames) !== undefined;
  return useMemo(
    () =>
      earlyNames === "none"
        ? NO_EARLY_READS
        : earlyNameReadElements(markdown, tree, references, earlyNames, rawHtml, namesHeld),
    [earlyNames, markdown, namesHeld, rawHtml, references, tree]
  );
}
